/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package models_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"go.bison9.com/agent/models"
	"go.bison9.com/agent/models/modelstest"
	"go.bison9.com/agent/spawnllm"
	"go.bison9.com/agent/spawnllm/common"
)

// errIdleTimeout is a streamed call's own timeout, as the API clients return it.
var errIdleTimeout = &common.IdleTimeoutError{Limit: 300 * time.Second}

// timeOut makes the model time out once, with the other models switched off
// for the call, which parks it for a timeout; the call is forgotten.
func (f *fixture) timeOut(t *testing.T, name string) {
	t.Helper()
	info, ok := f.cat.Get(name)
	if !ok {
		t.Fatalf("no model %q", name)
	}
	var others []string
	for _, n := range f.cat.Names() {
		if n != name && f.cat.Enabled(n) {
			others = append(others, n)
		}
	}
	if err := f.cat.Disable(others...); err != nil {
		t.Fatal(err)
	}
	f.fake.Script(info.Model.Model, modelstest.Fail(errIdleTimeout))
	discard(f.cat.Begin(models.Chat).Chat(context.Background(), alice, models.Request{}))
	f.fake.Script(info.Model.Model)
	if err := f.cat.Enable(others...); err != nil {
		t.Fatal(err)
	}
	if h, _ := f.cat.Get(name); h.Health.Available || h.Health.Reason != spawnllm.FailoverTimeout || !h.Health.TimedOut {
		t.Fatalf("%s is not parked for a timeout: %+v", name, h.Health)
	}
	f.fake.Reset()
	f.obs.reset()
}

// The model call's own timeout, idle or total, parks the model as a 5xx
// does: 1, 3 and 5 minutes, then server_error_minutes.
func TestChainOwnTimeoutParksModel(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"idle timeout", errIdleTimeout},
		{"total timeout", fmt.Errorf("cli timed out after 5m0s: %w", context.DeadlineExceeded)},
		// A connection that timed out, as the HTTP transport reports it.
		{"dial timeout", dialTimeout(t)},
		// Classified as a timeout by its text only: not parked, as before.
		{"timeout only in the text", errors.New("dial tcp 192.0.2.1:443: i/o timeout")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, three)
			f.fake.Script("claude-sonnet", modelstest.Fail(tc.err))
			if got := answeredBy(t, f.cat.Begin(models.Chat)); got != "gpt" {
				t.Fatalf("answered by %q, want gpt", got)
			}
			h, _ := f.cat.Get("sonnet")
			matches := errors.Is(tc.err, context.DeadlineExceeded)
			if h.Health.Available == matches {
				t.Fatalf("parked = %v, want %v (an error that is not a deadline is not the call's own timeout): %+v",
					!h.Health.Available, matches, h.Health)
			}
			if matches && (h.Health.Until.Sub(f.clock.Now()) != time.Minute || h.Health.Reason != spawnllm.FailoverTimeout) {
				t.Fatalf("health = %+v, want a 1m timeout park", h.Health)
			}
		})
	}
}

// dialTimeout is the error of a real connection attempt that ran out of time.
func dialTimeout(t *testing.T) error {
	t.Helper()
	_, err := net.DialTimeout("tcp", "192.0.2.1:443", time.Nanosecond)
	if err == nil {
		t.Fatal("dial with a 1ns timeout succeeded")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("dial error %v does not match context.DeadlineExceeded", err)
	}
	return err
}

// A call that ends because the caller's context passed its deadline records
// nothing, even when the client reports it as its own idle timeout: only a
// timeout with the caller's context still live cools the model.
func TestChainCallerDeadlineDoesNotPark(t *testing.T) {
	f := newFixture(t, three)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, _, err := f.cat.Begin(models.Chat).Do(ctx, func(ctx context.Context, _ models.Candidate) error {
		<-ctx.Done()
		return errIdleTimeout
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if h, _ := f.cat.Get("sonnet"); !h.Health.Available || h.Health.Failures != 0 {
		t.Fatalf("the caller's deadline was held against the model: %+v", h.Health)
	}
	if p, _, _, _ := f.obs.counts(); p != 0 {
		t.Fatal("a Parked event was sent")
	}
}

// With another model to call, a model parked for a timeout is skipped.
func TestChainSkipsTimeoutParkedModelWhenAnotherCanAnswer(t *testing.T) {
	f := newFixture(t, []spec{m("gpt-4", "openai", "gpt-4"), m("claude", "anthropic", "claude")})
	f.timeOut(t, "gpt-4")
	res, err := f.cat.Begin(models.Chat).Chat(t.Context(), alice, models.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Candidate.Name != "claude" || !slices.Equal(f.fake.Models(), []string{"claude"}) {
		t.Fatalf("answered by %q after calls %q, want claude only", res.Candidate.Name, f.fake.Models())
	}
	if got := describeAll(res.Attempts); !slices.Equal(got, []string{"gpt-4 skipped timeout"}) {
		t.Fatalf("attempts = %q", got)
	}
}

// When every model is parked, one parked by its own timeout is called anyway
// (logged), and a success clears its park; a model parked for any other
// reason is still skipped.
func TestChainLastResortCallsTimeoutParkedModel(t *testing.T) {
	var buf bytes.Buffer
	f := newFixture(t, []spec{m("claude", "anthropic", "claude"), m("gpt-4", "openai", "gpt-4")},
		models.WithLogger(slog.New(slog.NewTextHandler(&buf, nil))))
	f.park(t, "claude", 429)
	f.timeOut(t, "gpt-4")
	res, err := f.cat.Begin(models.Chat).Chat(t.Context(), alice, models.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Candidate.Name != "gpt-4" || !slices.Equal(f.fake.Models(), []string{"gpt-4"}) {
		t.Fatalf("answered by %q after calls %q, want gpt-4 only", res.Candidate.Name, f.fake.Models())
	}
	if got := describeAll(res.Attempts); !slices.Equal(got, []string{"claude skipped rate_limit"}) {
		t.Fatalf("attempts = %q", got)
	}
	if !strings.Contains(buf.String(), "model in cooldown after a timeout; trying it because every model in the list is in cooldown") ||
		!strings.Contains(buf.String(), "model=gpt-4") {
		t.Fatalf("no last-resort log line:\n%s", buf.String())
	}
	if h, _ := f.cat.Get("gpt-4"); !h.Health.Available || h.Health.Failures != 0 {
		t.Fatalf("a last-resort success left gpt-4 parked: %+v", h.Health)
	}
	if h, _ := f.cat.Get("claude"); h.Health.Available {
		t.Fatal("the rate-limited model was cleared")
	}
}

// A sole model that times out is still called on the next call, and a
// further timeout escalates its park; a sole model parked for a rate limit
// is not called.
func TestChainSoleModelLastResort(t *testing.T) {
	f := newFixture(t, []spec{m("grok", "xai", "grok")})
	f.timeOut(t, "grok")
	f.fake.Script("grok", modelstest.Fail(errIdleTimeout))
	if _, err := f.cat.Begin(models.Chat).Chat(t.Context(), alice, models.Request{}); !isExhausted(err) {
		t.Fatalf("err = %v, want exhausted", err)
	}
	if got := f.fake.Models(); !slices.Equal(got, []string{"grok"}) {
		t.Fatalf("calls = %q, want the sole model called", got)
	}
	if h, _ := f.cat.Get("grok"); h.Health.Failures != 2 || h.Health.Until.Sub(f.clock.Now()) != 3*time.Minute {
		t.Fatalf("health after a second timeout = %+v, want 2 failures and a 3m park", h.Health)
	}

	f.fake.Reset()
	f.fake.Script("grok")
	reply, err := f.cat.Default().Caller(models.Chat, alice, "").Complete(t.Context(), models.CompleteRequest{})
	if err != nil || reply.Model != "grok" {
		t.Fatalf("Complete = %+v, %v; want the sole model called as a last resort", reply, err)
	}
	if h, _ := f.cat.Get("grok"); !h.Health.Available {
		t.Fatalf("a success left the model parked: %+v", h.Health)
	}

	g := newFixture(t, []spec{m("grok", "xai", "grok")})
	g.park(t, "grok", 429)
	if _, err := g.cat.Begin(models.Chat).Chat(t.Context(), alice, models.Request{}); !isExhausted(err) {
		t.Fatalf("err = %v, want exhausted", err)
	}
	if n := len(g.fake.Calls()); n != 0 {
		t.Fatalf("a rate-limited sole model was called %d times", n)
	}
	if h, _ := g.cat.Get("grok"); h.Health.TimedOut {
		t.Fatal("a rate-limit park reported as a timeout's")
	}
	if _, err := g.cat.Default().Caller(models.Chat, alice, "").Complete(t.Context(), models.CompleteRequest{}); err == nil {
		t.Fatal("Complete called a rate-limited sole model")
	}
}

// A model whose timeout park was replaced by a later failure of another kind
// is no longer a last resort.
func TestChainLastResortFollowsTheCurrentPark(t *testing.T) {
	f := newFixture(t, []spec{m("grok", "xai", "grok")})
	f.timeOut(t, "grok")
	f.fake.Script("grok", modelstest.Status(429, 0))
	discard(f.cat.Begin(models.Chat).Chat(t.Context(), alice, models.Request{}))
	f.fake.Reset()
	if _, err := f.cat.Begin(models.Chat).Chat(t.Context(), alice, models.Request{}); !isExhausted(err) {
		t.Fatalf("err = %v, want exhausted", err)
	}
	if n := len(f.fake.Calls()); n != 0 {
		t.Fatalf("a model now parked for a rate limit was called %d times", n)
	}
}
