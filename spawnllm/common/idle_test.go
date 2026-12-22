/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package common

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestIsEventStream(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		body        string
		want        bool
	}{
		{"declared event stream", "text/event-stream; charset=utf-8", `{"not":"read"}`, true},
		{"declared JSON", "application/json", "data: x\n\n", false},
		{"declared HTML", "text/html", "data: x\n\n", false},
		{"undeclared data line", "", "\n\ndata: {}\n\n", true},
		{"undeclared comment", "text/plain", ": keep-alive\n\n", true},
		{"undeclared JSON", "text/plain; charset=utf-8", "  \n{\"choices\":[]}", false},
		{"undeclared HTML", "", "<html></html>", false},
		{"empty body", "", "", false},
		{"only space", "", " \r\n\t", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tt.body))}
			if tt.contentType != "" {
				resp.Header.Set("Content-Type", tt.contentType)
			}
			if got := IsEventStream(resp); got != tt.want {
				t.Errorf("IsEventStream = %v, want %v", got, tt.want)
			}
			// Looking at the body never loses any of it.
			if got, err := io.ReadAll(resp.Body); err != nil || string(got) != tt.body {
				t.Errorf("body after = %q, %v; want %q", got, err, tt.body)
			}
		})
	}
}

func TestIdleWatch_FiresWithoutData(t *testing.T) {
	ctx, w := WatchIdle(t.Context(), 20*time.Millisecond)
	defer w.Stop()
	<-ctx.Done()
	err := w.Err(ctx.Err())
	if idle, ok := errors.AsType[*IdleTimeoutError](err); !ok || idle.Limit != 20*time.Millisecond {
		t.Fatalf("Err = %v, want an idle timeout of 20ms", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("idle timeout does not match context.DeadlineExceeded")
	}
}

func TestIdleWatch_TouchKeepsItAlive(t *testing.T) {
	ctx, w := WatchIdle(t.Context(), 50*time.Millisecond)
	defer w.Stop()
	body := w.Body(io.NopCloser(strings.NewReader("abc")))
	buf := make([]byte, 1)
	// Three reads 20ms apart take longer in all than the limit.
	for range 3 {
		time.Sleep(20 * time.Millisecond)
		if _, err := body.Read(buf); err != nil {
			t.Fatalf("Read: %v", err)
		}
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("context ended (%v) though data kept arriving", err)
	}
}

func TestIdleWatch_CallerCancelWins(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	ctx, w := WatchIdle(parent, 10*time.Millisecond)
	defer w.Stop()
	<-ctx.Done()
	cancel()
	if err := w.Err(context.Canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Err = %v, want the caller's context.Canceled", err)
	}
}

func TestIdleWatch_StopAndNoLimit(t *testing.T) {
	ctx, w := WatchIdle(t.Context(), 10*time.Millisecond)
	w.Stop()
	<-ctx.Done() // Stop ends the context ...
	time.Sleep(30 * time.Millisecond)
	if err := w.Err(context.Canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Err after Stop = %v, want it unchanged", err) // ... but never fires.
	}

	ctx, w = WatchIdle(t.Context(), 0)
	defer w.Stop()
	w.Touch()
	if ctx.Err() != nil || w.Err(nil) != nil {
		t.Fatal("a watch with no limit ended the call")
	}
}

func TestIdleTimeoutError_Message(t *testing.T) {
	tests := map[time.Duration]string{
		300 * time.Second:       "no data from the model for 300 seconds",
		time.Second:             "no data from the model for 1 second",
		50 * time.Millisecond:   "no data from the model for 50ms",
		1500 * time.Millisecond: "no data from the model for 1.5s",
	}
	for limit, want := range tests {
		if got := (&IdleTimeoutError{Limit: limit}).Error(); got != want {
			t.Errorf("Error() = %q, want %q", got, want)
		}
	}
}
