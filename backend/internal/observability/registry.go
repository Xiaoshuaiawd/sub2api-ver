// Package observability provides bounded, process-local metrics. Scrapes never call business dependencies.
package observability

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Kind uint8

const (
	Counter Kind = iota
	Gauge
	Histogram
)

type Label struct {
	Name   string
	Values []string
}
type Definition struct {
	Name, Help string
	Type       Kind
	Labels     []Label
	Buckets    []float64
	MaxSeries  int
}
type Config struct {
	Enabled            bool
	MaxSeriesPerMetric int
	IDAllowlist        []string
}
type family struct {
	def       Definition
	counter   *prometheus.CounterVec
	gauge     *prometheus.GaugeVec
	histogram *prometheus.HistogramVec
	mu        sync.Mutex
	seen      map[string]bool
	snapshots map[string]float64
	limit     int
}
type registry struct {
	prom     *prometheus.Registry
	families map[string]*family
	overflow *prometheus.CounterVec
}

var catalogMu sync.Mutex
var catalog = map[string]Definition{}
var current atomic.Pointer[registry]

// Define is intended for package initialization, before Initialize.
func Define(d Definition) {
	catalogMu.Lock()
	defer catalogMu.Unlock()
	if _, exists := catalog[d.Name]; exists {
		panic("duplicate metric: " + d.Name)
	}
	catalog[d.Name] = d
}
func Active() bool { return current.Load() != nil }
func Initialize(c Config, version, commit string) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			current.Store(nil)
			err = fmt.Errorf("monitoring initialization: %v", recovered)
		}
	}()
	current.Store(nil)
	if !c.Enabled {
		return nil
	}
	r := &registry{prom: prometheus.NewRegistry(), families: map[string]*family{}}
	r.overflow = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sub2api_metrics_label_overflow_total", Help: "Updates normalized or dropped by cardinality protection."}, []string{"metric", "reason"})
	r.prom.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}), r.overflow)
	build := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "sub2api_build_info", Help: "Build information."}, []string{"version", "commit"})
	r.prom.MustRegister(build)
	build.WithLabelValues(version, commit).Set(1)
	catalogMu.Lock()
	defer catalogMu.Unlock()
	for name, d := range catalog {
		if !strings.HasPrefix(name, "sub2api_") {
			return fmt.Errorf("invalid metric name %q", name)
		}
		f := &family{def: d, seen: map[string]bool{}, snapshots: map[string]float64{}, limit: d.MaxSeries}
		if f.limit <= 0 {
			f.limit = c.MaxSeriesPerMetric
		}
		if f.limit <= 0 {
			f.limit = 1024
		}
		names := make([]string, len(d.Labels))
		for i, l := range d.Labels {
			names[i] = l.Name
			if len(l.Values) == 0 && strings.HasSuffix(l.Name, "_id") {
				f.def.Labels = append([]Label(nil), f.def.Labels...)
				f.def.Labels[i].Values = append([]string(nil), c.IDAllowlist...)
			}
		}
		var collector prometheus.Collector
		switch d.Type {
		case Counter:
			f.counter = prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: d.Help}, names)
			collector = f.counter
		case Gauge:
			f.gauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: name, Help: d.Help}, names)
			collector = f.gauge
		case Histogram:
			f.histogram = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: name, Help: d.Help, Buckets: d.Buckets}, names)
			collector = f.histogram
		default:
			return fmt.Errorf("invalid type for %s", name)
		}
		if err := r.prom.Register(collector); err != nil {
			return err
		}
		r.families[name] = f
	}
	current.Store(r)
	return nil
}
func Handler() http.Handler {
	if r := current.Load(); r != nil {
		return promhttp.HandlerFor(r.prom, promhttp.HandlerOpts{MaxRequestsInFlight: 2})
	}
	return http.NotFoundHandler()
}
func Add(name string, v float64, labels ...string)     { update(name, v, 0, labels) }
func Set(name string, v float64, labels ...string)     { update(name, v, 1, labels) }
func Observe(name string, v float64, labels ...string) { update(name, v, 2, labels) }
func update(name string, v float64, op int, labels []string) {
	r := current.Load()
	if r == nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	f := r.families[name]
	if f == nil || len(labels) != len(f.def.Labels) {
		return
	}
	values := make([]string, len(labels))
	normalized := false
	for i, value := range labels {
		values[i] = "other"
		for _, allowed := range f.def.Labels[i].Values {
			if value == allowed {
				values[i] = value
				break
			}
		}
		if values[i] != value && !(strings.HasSuffix(f.def.Labels[i].Name, "_id") && validMetricID(value)) {
			normalized = true
		}
	}
	if normalized {
		r.overflow.WithLabelValues(name, "value").Inc()
	}
	key := strings.Join(values, "\xff")
	f.mu.Lock()
	if !f.seen[key] {
		if len(f.seen) >= f.limit {
			f.mu.Unlock()
			r.overflow.WithLabelValues(name, "series").Inc()
			return
		}
		f.seen[key] = true
	}
	f.mu.Unlock()
	switch op {
	case 0:
		if f.counter != nil && v >= 0 {
			f.counter.WithLabelValues(values...).Add(v)
		} else if f.gauge != nil {
			f.gauge.WithLabelValues(values...).Add(v)
		}
	case 1:
		if f.gauge != nil {
			f.gauge.WithLabelValues(values...).Set(v)
		}
	case 2:
		if f.histogram != nil && v >= 0 {
			f.histogram.WithLabelValues(values...).Observe(v)
		}
	}
}

// SetCounter mirrors an existing process-local monotonic counter without double counting snapshots.
// A decrease is treated as a source reset; the exported counter remains monotonic.
func SetCounter(name string, value float64, labels ...string) {
	r := current.Load()
	if r == nil || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return
	}
	f := r.families[name]
	if f == nil || f.counter == nil {
		return
	}
	normalized, ok := f.normalize(labels)
	if !ok {
		return
	}
	key := strings.Join(normalized, "\xff")
	f.mu.Lock()
	if !f.seen[key] {
		if len(f.seen) >= f.limit {
			f.mu.Unlock()
			r.overflow.WithLabelValues(name, "series").Inc()
			return
		}
		f.seen[key] = true
	}
	previous := f.snapshots[key]
	delta := value - previous
	if delta < 0 {
		delta = value
	}
	f.snapshots[key] = value
	f.counter.WithLabelValues(normalized...).Add(delta)
	f.mu.Unlock()
}
func (f *family) normalize(labels []string) ([]string, bool) {
	if len(labels) != len(f.def.Labels) {
		return nil, false
	}
	out := make([]string, len(labels))
	for i, v := range labels {
		out[i] = "other"
		for _, a := range f.def.Labels[i].Values {
			if v == a {
				out[i] = v
				break
			}
		}
	}
	return out, true
}

// Delete removes gauge snapshot series when their owner relinquishes a lease.
func Delete(name string, labels ...string) {
	r := current.Load()
	if r == nil {
		return
	}
	f := r.families[name]
	if f == nil || f.gauge == nil {
		return
	}
	values, ok := f.normalize(labels)
	if !ok {
		return
	}
	f.mu.Lock()
	f.gauge.DeleteLabelValues(values...)
	delete(f.seen, strings.Join(values, "\xff"))
	f.mu.Unlock()
}

// validMetricID recognizes the canonical positive int64 IDs emitted by MetricID.
// Expected omission from an ID allowlist is aggregation, not a cardinality violation.
func validMetricID(value string) bool {
	if len(value) == 0 || len(value) > 19 || value[0] < '1' || value[0] > '9' {
		return false
	}
	for i := 1; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	_, err := strconv.ParseInt(value, 10, 64)
	return err == nil
}
