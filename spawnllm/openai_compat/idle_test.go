/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package openai_compat

import (
	"context"
	"testing"
	"time"

	"go.bison9.com/agent/spawnllm/common"
	"go.bison9.com/agent/spawnllm/internal/streamtest"
)

// chatEvents is a streamed reply with text, a tool call and usage.
var chatEvents = []string{
	"data: " + `{"model":"gpt-4o","choices":[{"delta":{"content":"Hel"}}]}` + "\n\n",
	"data: " + `{"choices":[{"delta":{"content":"lo"}}]}` + "\n\n",
	"data: " + `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":"}}]}}]}` + "\n\n",
	"data: " + `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"bob\"}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n",
	"data: " + `{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}` + "\n\n",
	"data: [DONE]\n\n",
}

func TestChat_IdleTimeout(t *testing.T) {
	const limit = 100 * time.Millisecond
	tests := []struct {
		name  string
		reply streamtest.Reply
		// wantIdle is whether the call must fail for want of data.
		wantIdle bool
	}{
		{name: "whole reply at once", reply: streamtest.Reply{Chunks: streamtest.Spread(0, chatEvents...)}},
		{name: "longer in all than the limit, no gap over it", reply: streamtest.Reply{Chunks: streamtest.Spread(limit/4, chatEvents...)}},
		{name: "stalls mid-body", reply: streamtest.Reply{Chunks: streamtest.Spread(0, chatEvents[:2]...), Stall: true}, wantIdle: true},
		{name: "headers never come", reply: streamtest.Reply{HeaderDelay: time.Minute}, wantIdle: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := streamtest.New(t, tt.reply)
			p := NewProvider("key", srv.URL, "", WithRequestTimeout(limit))
			start := time.Now()
			// No delta callback: the call streams all the same.
			out, err := p.Chat(t.Context(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "gpt-4o", nil)
			if body := srv.Bodies(); len(body) != 1 || body[0]["stream"] != true || body[0]["stream_options"] == nil {
				t.Fatalf("request bodies = %v, want one with stream and stream_options", body)
			}
			if tt.wantIdle {
				streamtest.AssertIdle(t, err, limit, start)
				if out == nil || out.Status == nil || out.Status.Success {
					t.Fatalf("Status = %+v, want a failed one", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("Chat() error = %v", err)
			}
			if out.Content != "Hello" {
				t.Errorf("Content = %q, want Hello", out.Content)
			}
			if len(out.ToolCalls) != 1 || out.ToolCalls[0].Name != "lookup" || out.ToolCalls[0].Arguments["q"] != "bob" {
				t.Errorf("ToolCalls = %+v, want lookup(q=bob)", out.ToolCalls)
			}
			if out.Usage == nil || out.Usage.TotalTokens != 7 {
				t.Errorf("Usage = %+v, want 7 tokens in all", out.Usage)
			}
			if out.FinishReason != "tool_calls" || !out.Status.Success || out.Status.BytesReceived == 0 {
				t.Errorf("FinishReason = %q, Status = %+v", out.FinishReason, out.Status)
			}
		})
	}
}

// TestChat_CallerCancelMidStream: the caller's cancellation ends a stalled
// stream at once and is reported as itself, not as a timeout.
func TestChat_CallerCancelMidStream(t *testing.T) {
	srv := streamtest.New(t, streamtest.Reply{Chunks: streamtest.Spread(0, chatEvents[:1]...), Stall: true})
	p := NewProvider("key", srv.URL, "", WithRequestTimeout(time.Minute))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start := time.Now()
	_, err := p.Chat(ctx, testID, []Message{{Role: "user", Content: "hi"}}, nil, "gpt-4o",
		map[string]any{common.TextDeltaOption: func(string) { cancel() }})
	streamtest.AssertCanceled(t, err, start)
}
