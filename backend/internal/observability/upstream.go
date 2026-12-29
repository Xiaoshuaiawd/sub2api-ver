package observability

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"
)

// ObserveUpstreamHTTP surrounds an actual HTTP exchange, preserving body streaming.
// A 2xx status is deliberately called http_success, never semantic success.
func ObserveUpstreamHTTP(req *http.Request, exchange func() (*http.Response, error)) (*http.Response, error) {
	if !Active() || GatewayFromContext(req.Context()) == nil {
		return exchange()
	}
	p, e := "other", "other"
	accountID, channelID := int64(0), int64(0)
	if o := GatewayFromContext(req.Context()); o != nil {
		o.mu.Lock()
		p, e = o.platform, o.endpoint
		accountID, channelID = o.accountID, o.channelID
		o.mu.Unlock()
	}
	started := time.Now()
	resp, err := exchange()
	finish := func(outcome string) {
		Add("sub2api_upstream_attempts_total", 1, p, e, outcome)
		Add("sub2api_upstream_account_attempts_total", 1, p, MetricID(accountID), outcome)
		Add("sub2api_upstream_channel_attempts_total", 1, p, MetricID(channelID), outcome)
		Observe("sub2api_upstream_attempt_duration_seconds", time.Since(started).Seconds(), p, e)
	}
	if err != nil {
		outcome := "transport_error"
		if req.Context().Err() == context.Canceled {
			outcome = "client_cancel"
		}
		finish(outcome)
		return resp, err
	}
	Observe("sub2api_upstream_ttfb_seconds", time.Since(started).Seconds(), p, e)
	outcome := "http_success"
	if resp.StatusCode >= 400 {
		outcome = "http_error"
	}
	if resp.Body == nil {
		finish(outcome)
		return resp, nil
	}
	resp.Body = &observedUpstreamBody{ReadCloser: resp.Body, finish: finish, outcome: outcome, ctx: req.Context()}
	return resp, nil
}

type observedUpstreamBody struct {
	io.ReadCloser
	mu      sync.Mutex
	once    sync.Once
	finish  func(string)
	outcome string
	ctx     context.Context
}

func (b *observedUpstreamBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.mu.Lock()
		b.outcome = "body_error"
		b.mu.Unlock()
	}
	return n, err
}
func (b *observedUpstreamBody) Close() error {
	b.mu.Lock()
	if b.ctx.Err() == context.Canceled {
		b.outcome = "client_cancel"
	}
	b.mu.Unlock()
	err := b.ReadCloser.Close()
	b.once.Do(func() {
		b.mu.Lock()
		o := b.outcome
		if err != nil && o == "http_success" {
			o = "body_error"
		}
		b.mu.Unlock()
		b.finish(o)
	})
	return err
}
