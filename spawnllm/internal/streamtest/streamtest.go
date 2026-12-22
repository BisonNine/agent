/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

// Package streamtest serves model replies in timed pieces, for the tests of
// the streaming providers: a stream that keeps sending, one that stalls, and
// one whose headers never come.
package streamtest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"go.bison9.com/agent/spawnllm/common"
)

// Chunk is one piece of a reply, written and flushed after Delay.
type Chunk struct {
	Delay time.Duration
	Data  string
}

// Reply is how the server answers every request.
type Reply struct {
	// ContentType defaults to text/event-stream.
	ContentType string
	// HeaderDelay is the wait before the status and headers are sent.
	HeaderDelay time.Duration
	Chunks      []Chunk
	// Stall keeps the connection open after the chunks until the client
	// gives up.
	Stall bool
}

// Server is a test server answering with a Reply.
type Server struct {
	*httptest.Server

	mu     sync.Mutex
	bodies []map[string]any
}

// New starts a server answering with reply; it is closed when the test ends.
// Each wait ends early when the client goes away.
func New(t *testing.T, reply Reply) *Server {
	t.Helper()
	s := &Server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		s.mu.Lock()
		s.bodies = append(s.bodies, body)
		s.mu.Unlock()

		wait := func(d time.Duration) bool {
			if d <= 0 {
				return true
			}
			select {
			case <-time.After(d):
				return true
			case <-r.Context().Done():
				return false
			}
		}
		if !wait(reply.HeaderDelay) {
			return
		}
		ct := reply.ContentType
		if ct == "" {
			ct = "text/event-stream"
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(http.StatusOK)
		rc := http.NewResponseController(w)
		if err := rc.Flush(); err != nil {
			return
		}
		for _, c := range reply.Chunks {
			if !wait(c.Delay) {
				return
			}
			if _, err := w.Write([]byte(c.Data)); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
		if reply.Stall {
			<-r.Context().Done()
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// Bodies returns the decoded request bodies received so far.
func (s *Server) Bodies() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.bodies...)
}

// Spread returns data as chunks of one SSE event each, every one sent after
// gap: a reply that takes len(events)*gap in all while no gap exceeds gap.
func Spread(gap time.Duration, events ...string) []Chunk {
	out := make([]Chunk, 0, len(events))
	for _, e := range events {
		out = append(out, Chunk{Delay: gap, Data: e})
	}
	return out
}

// AssertIdle checks err is the idle timeout of limit, reported as a
// deadline, in plain words, and that the call returned soon after start.
func AssertIdle(t *testing.T, err error, limit time.Duration, start time.Time) {
	t.Helper()
	idle, ok := errors.AsType[*common.IdleTimeoutError](err)
	if !ok || idle.Limit != limit {
		t.Fatalf("err = %v, want an idle timeout of %s", err, limit)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err does not match context.DeadlineExceeded")
	}
	if want := "no data from the model for " + limit.String(); err.Error() != want {
		t.Errorf("err = %q, want %q", err.Error(), want)
	}
	AssertPrompt(t, start)
}

// AssertCanceled checks err is the caller's cancellation, not an idle
// timeout, and that the call returned soon after start.
func AssertCanceled(t *testing.T, err error, start time.Time) {
	t.Helper()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if _, idle := errors.AsType[*common.IdleTimeoutError](err); idle {
		t.Fatalf("err = %v, reported as an idle timeout", err)
	}
	AssertPrompt(t, start)
}

// AssertPrompt fails when more than a few seconds passed since start: a
// call that should end at once did not.
func AssertPrompt(t *testing.T, start time.Time) {
	t.Helper()
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("returned after %s", elapsed)
	}
}
