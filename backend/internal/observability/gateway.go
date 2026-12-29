package observability

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
)

type gatewayContextKey struct{}

// GatewayObservation owns one logical HTTP request or websocket turn. It never retains bodies or credentials.
type GatewayObservation struct {
	mu                                     sync.Mutex
	started, first, last                   time.Time
	maxGap                                 time.Duration
	platform, endpoint, transport, outcome string
	accountID, channelID                   int64
	groupID                                int64
	tokens                                 [4]int
	startedRecorded                        bool
	finished                               bool
}

var gatewayActive = struct {
	sync.Mutex
	requests map[*GatewayObservation]struct{}
}{requests: map[*GatewayObservation]struct{}{}}

func GatewayEndpoint(path string) string {
	switch {
	case strings.Contains(path, "generateContent"), strings.Contains(path, "streamGenerateContent"):
		return "generate_content"
	case strings.Contains(path, "count_tokens"), strings.Contains(path, "input_tokens"):
		return "count_tokens"
	case strings.Contains(path, "chat/completions"):
		return "chat_completions"
	case strings.Contains(path, "responses"):
		return "responses"
	case strings.Contains(path, "messages"):
		return "messages"
	case strings.Contains(path, "embeddings"):
		return "embeddings"
	case strings.Contains(path, "images"):
		return "images"
	case strings.Contains(path, "videos"):
		return "videos"
	case strings.Contains(path, "models"):
		return "models"
	default:
		return "other"
	}
}
func GatewayPlatform(platform string) string {
	for _, v := range gatewayPlatforms {
		if platform == v {
			return v
		}
	}
	return "other"
}
func BeginGateway(ctx context.Context, platform, endpoint, transport string) (context.Context, *GatewayObservation) {
	if !Active() {
		return ctx, nil
	}
	o := &GatewayObservation{started: time.Now(), platform: GatewayPlatform(platform), endpoint: endpoint, transport: transport, outcome: "unclassified"}
	if o.platform != "other" {
		Add("sub2api_gateway_requests_started_total", 1, o.platform, o.endpoint, o.transport)
		o.startedRecorded = true
		if isTextEndpoint(o.endpoint) {
			seedGatewaySLO(o.platform)
		}
	}
	Add("sub2api_gateway_inflight", 1, o.platform, o.endpoint, o.transport)
	gatewayActive.Lock()
	if len(gatewayActive.requests) < 32768 {
		gatewayActive.requests[o] = struct{}{}
	} else {
		Add("sub2api_gateway_active_tracking_overflow_total", 1)
	}
	gatewayActive.Unlock()
	return context.WithValue(ctx, gatewayContextKey{}, o), o
}
func GatewayFromContext(ctx context.Context) *GatewayObservation {
	if ctx == nil {
		return nil
	}
	switch value := ctx.Value(gatewayContextKey{}).(type) {
	case *GatewayObservation:
		return value
	case *GatewaySlot:
		return value.Get()
	default:
		return nil
	}
}
func (o *GatewayObservation) Result(outcome string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.finished {
		o.outcome = outcome
	}
}
func (o *GatewayObservation) Platform(platform string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	p := GatewayPlatform(platform)
	if !o.finished && !o.startedRecorded && p != "other" {
		Add("sub2api_gateway_requests_started_total", 1, p, o.endpoint, o.transport)
		if isTextEndpoint(o.endpoint) {
			seedGatewaySLO(p)
		}
		o.startedRecorded = true
	}
	if !o.finished && p != o.platform {
		Add("sub2api_gateway_inflight", -1, o.platform, o.endpoint, o.transport)
		o.platform = p
		Add("sub2api_gateway_inflight", 1, o.platform, o.endpoint, o.transport)
	}
}

// Output updates only request-local timing. Histogram updates occur once at Finish.
// Call only after a successful semantic output write, excluding heartbeat and metadata.
func (o *GatewayObservation) Output() {
	if o == nil {
		return
	}
	now := time.Now()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.finished {
		return
	}
	if o.first.IsZero() {
		o.first = now
	}
	if !o.last.IsZero() && now.Sub(o.last) > o.maxGap {
		o.maxGap = now.Sub(o.last)
	}
	o.last = now
}
func (o *GatewayObservation) Finish(outcome string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	if o.finished {
		o.mu.Unlock()
		return
	}
	if !o.startedRecorded {
		Add("sub2api_gateway_requests_started_total", 1, o.platform, o.endpoint, o.transport)
		o.startedRecorded = true
	}
	o.finished = true
	if outcome != "" {
		o.outcome = outcome
	}
	p, e, t, r := o.platform, o.endpoint, o.transport, o.outcome
	first, gap, started, tokens, groupID := o.first, o.maxGap, o.started, o.tokens, o.groupID
	o.mu.Unlock()
	gatewayActive.Lock()
	delete(gatewayActive.requests, o)
	gatewayActive.Unlock()
	Add("sub2api_gateway_inflight", -1, p, e, t)
	Add("sub2api_gateway_requests_total", 1, p, e, t, r)
	Add("sub2api_group_requests_total", 1, MetricID(groupID), r)
	Observe("sub2api_gateway_request_duration_seconds", time.Since(started).Seconds(), p, e, t)
	if !first.IsZero() {
		Observe("sub2api_gateway_ttft_seconds", first.Sub(started).Seconds(), p, e, "text")
		Observe("sub2api_gateway_stream_max_gap_seconds", gap.Seconds(), p, e)
	} else if isTextEndpoint(e) && r != "success" {
		Add("sub2api_gateway_no_first_output_total", 1, p, e, r)
	}
	for i, direction := range []string{"input", "output", "cache_read", "cache_creation"} {
		if tokens[i] > 0 {
			Add("sub2api_gateway_tokens_total", float64(tokens[i]), p, e, direction)
		}
	}
	if !isTextEndpoint(e) {
		return
	}
	seedGatewaySLO(p)
	switch r {
	case "success":
		Add("sub2api_gateway_slo_requests_total", 1, p, "good")
	case "upstream_error", "internal_error", "capacity_reject", "unclassified":
		Add("sub2api_gateway_slo_requests_total", 1, p, "bad")
	}
}
func isTextEndpoint(e string) bool {
	return e == "responses" || e == "messages" || e == "chat_completions" || e == "generate_content"
}

// SnapshotGateway reads process memory only. No dependency calls or per-token metric updates.
func SnapshotGateway() {
	if !Active() {
		return
	}
	type key struct{ p, e, t string }
	type stat struct{ waiting, stalled, age float64 }
	stats := map[key]stat{}
	now := time.Now()
	gatewayActive.Lock()
	requests := make([]*GatewayObservation, 0, len(gatewayActive.requests))
	for o := range gatewayActive.requests {
		requests = append(requests, o)
	}
	gatewayActive.Unlock()
	for _, o := range requests {
		o.mu.Lock()
		if o.finished {
			o.mu.Unlock()
			continue
		}
		k := key{o.platform, o.endpoint, o.transport}
		s := stats[k]
		age := now.Sub(o.started).Seconds()
		if age > s.age {
			s.age = age
		}
		if isTextEndpoint(o.endpoint) {
			if o.first.IsZero() {
				s.waiting++
			}
			last := o.last
			if last.IsZero() {
				last = o.started
			}
			if now.Sub(last) >= 60*time.Second {
				s.stalled++
			}
		}
		stats[k] = s
		o.mu.Unlock()
	}
	for _, p := range gatewayPlatforms {
		for _, e := range gatewayEndpoints {
			for _, t := range gatewayTransports {
				s := stats[key{p, e, t}]
				Set("sub2api_gateway_waiting_first_output", s.waiting, p, e, t)
				Set("sub2api_gateway_stalled_requests", s.stalled, p, e, t)
				Set("sub2api_gateway_oldest_active_seconds", s.age, p, e, t)
			}
		}
	}
}

func (o *GatewayObservation) Identity(accountID, channelID int64) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if accountID > 0 {
		o.accountID = accountID
	}
	if channelID > 0 {
		o.channelID = channelID
	}
}
func (o *GatewayObservation) Usage(input, output, cacheRead, cacheCreation int) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.finished {
		o.tokens = [4]int{input, output, cacheRead, cacheCreation}
	}
}
func MetricID(id int64) string {
	if id <= 0 {
		return "other"
	}
	return strconv.FormatInt(id, 10)
}

func seedGatewaySLO(platform string) {
	Add("sub2api_gateway_slo_requests_total", 0, platform, "good")
	Add("sub2api_gateway_slo_requests_total", 0, platform, "bad")
}

func (o *GatewayObservation) Group(id int64) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.finished && id > 0 {
		o.groupID = id
	}
}

// GatewaySlot carries the current websocket turn through a stable connection context.
// Only a pointer is retained; lookup reads process memory and never performs I/O.
type GatewaySlot struct {
	mu          sync.RWMutex
	observation *GatewayObservation
}

func (s *GatewaySlot) Set(o *GatewayObservation) { s.mu.Lock(); s.observation = o; s.mu.Unlock() }
func (s *GatewaySlot) Get() *GatewayObservation {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.observation
}
func ContextWithGatewaySlot(ctx context.Context, slot *GatewaySlot) context.Context {
	return context.WithValue(ctx, gatewayContextKey{}, slot)
}
