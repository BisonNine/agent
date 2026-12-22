/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package anthropicmessages

import (
	"context"
	"testing"
	"time"

	"go.bison9.com/agent/spawnllm/common"
	"go.bison9.com/agent/spawnllm/internal/streamtest"
)

// messagesEvents is a streamed reply with text, a tool call and usage.
var messagesEvents = []string{
	"event: message_start\ndata: " + `{"type":"message_start","message":{"model":"claude-test","usage":{"input_tokens":4,"output_tokens":1}}}` + "\n\n",
	"data: " + `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n",
	"data: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}` + "\n\n",
	"data: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}` + "\n\n",
	"data: " + `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup"}}` + "\n\n",
	"data: " + `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"bob\"}"}}` + "\n\n",
	"data: " + `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":3}}` + "\n\n",
	"data: " + `{"type":"message_stop"}` + "\n\n",
}

// newIdleProvider is a provider on url whose chat calls wait limit for data.
func newIdleProvider(url string, limit time.Duration) *Provider {
	p := NewProvider("k", url)
	p.requestTimeout = limit
	return p
}

func TestChat_IdleTimeout(t *testing.T) {
	const limit = 100 * time.Millisecond
	tests := []struct {
		name     string
		reply    streamtest.Reply
		wantIdle bool
	}{
		{name: "whole reply at once", reply: streamtest.Reply{Chunks: streamtest.Spread(0, messagesEvents...)}},
		{name: "longer in all than the limit, no gap over it", reply: streamtest.Reply{Chunks: streamtest.Spread(limit/4, messagesEvents...)}},
		{name: "stalls mid-body", reply: streamtest.Reply{Chunks: streamtest.Spread(0, messagesEvents[:3]...), Stall: true}, wantIdle: true},
		{name: "headers never come", reply: streamtest.Reply{HeaderDelay: time.Minute}, wantIdle: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := streamtest.New(t, tt.reply)
			p := newIdleProvider(srv.URL, limit)
			start := time.Now()
			// No delta callback: the call streams all the same.
			out, err := p.Chat(t.Context(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "claude-test",
				map[string]any{"max_tokens": 64})
			if body := srv.Bodies(); len(body) != 1 || body[0]["stream"] != true {
				t.Fatalf("request bodies = %v, want one with stream", body)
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
			if out.Usage == nil || out.Usage.PromptTokens != 4 || out.Usage.CompletionTokens != 3 {
				t.Errorf("Usage = %+v, want 4 in and 3 out", out.Usage)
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
	srv := streamtest.New(t, streamtest.Reply{Chunks: streamtest.Spread(0, messagesEvents[:3]...), Stall: true})
	p := newIdleProvider(srv.URL, time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start := time.Now()
	_, err := p.Chat(ctx, testID, []Message{{Role: "user", Content: "hi"}}, nil, "claude-test",
		map[string]any{"max_tokens": 64, common.TextDeltaOption: func(string) { cancel() }})
	streamtest.AssertCanceled(t, err, start)
}
