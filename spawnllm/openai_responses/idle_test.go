/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package openai_responses

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.bison9.com/agent/spawnllm/common"
	"go.bison9.com/agent/spawnllm/internal/streamtest"
)

// responsesEvents is a streamed reply with text, a tool call and usage.
var responsesEvents = []string{
	"event: response.output_text.delta\ndata: " + `{"type":"response.output_text.delta","delta":"Hel"}` + "\n\n",
	"data: " + `{"type":"response.output_text.delta","delta":"lo"}` + "\n\n",
	"data: " + `{"type":"response.completed","response":{"status":"completed","output":[` +
		`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]},` +
		`{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"bob\"}"}],` +
		`"usage":{"input_tokens":4,"output_tokens":3,"total_tokens":7}}}` + "\n\n",
	"data: [DONE]\n\n",
}

func TestChat_IdleTimeout(t *testing.T) {
	const limit = 100 * time.Millisecond
	tests := []struct {
		name     string
		reply    streamtest.Reply
		wantIdle bool
	}{
		{name: "whole reply at once", reply: streamtest.Reply{Chunks: streamtest.Spread(0, responsesEvents...)}},
		{name: "longer in all than the limit, no gap over it", reply: streamtest.Reply{Chunks: streamtest.Spread(limit/3, responsesEvents...)}},
		{name: "stalls mid-body", reply: streamtest.Reply{Chunks: streamtest.Spread(0, responsesEvents[:2]...), Stall: true}, wantIdle: true},
		{name: "headers never come", reply: streamtest.Reply{HeaderDelay: time.Minute}, wantIdle: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := streamtest.New(t, tt.reply)
			p := NewProvider("k", srv.URL, "", WithRequestTimeout(limit))
			start := time.Now()
			// No delta callback: the call streams all the same.
			out, err := p.Chat(t.Context(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "gpt-5", nil)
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
			if len(out.ToolCalls) != 1 || common.ToolCallName(out.ToolCalls[0]) != "lookup" ||
				common.ToolCallInput(out.ToolCalls[0], nil)["q"] != "bob" {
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

// TestChat_StreamIncomplete: a reply cut short (response.incomplete) is
// returned as a single reply would be, not as an error.
func TestChat_StreamIncomplete(t *testing.T) {
	srv := streamtest.New(t, streamtest.Reply{Chunks: streamtest.Spread(0,
		"data: "+`{"type":"response.output_text.delta","delta":"Hel"}`+"\n\n",
		"data: "+`{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[`+
			`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hel"}]}]}}`+"\n\n",
	)})
	out, err := NewProvider("k", srv.URL, "").Chat(t.Context(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "gpt-5", nil)
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if out.Content != "Hel" || out.FinishReason != "length" {
		t.Fatalf("Content = %q, FinishReason = %q, want Hel and length", out.Content, out.FinishReason)
	}
}

// TestChat_StreamFailed: a failed response is an error carrying its message.
func TestChat_StreamFailed(t *testing.T) {
	srv := streamtest.New(t, streamtest.Reply{Chunks: streamtest.Spread(0,
		"data: "+`{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"upstream broke"}}}`+"\n\n",
	)})
	out, err := NewProvider("k", srv.URL, "").Chat(t.Context(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "gpt-5", nil)
	if err == nil || err.Error() == "" || out == nil || out.Status == nil || out.Status.Success {
		t.Fatalf("Chat() = %+v, %v; want a failure", out, err)
	}
	if statusErr, ok := errors.AsType[*common.HTTPStatusError](err); !ok || statusErr.BodyPreview != "upstream broke" {
		t.Fatalf("err = %v, want the response's error message", err)
	}
}

// TestChat_CallerCancelMidStream: the caller's cancellation ends a stalled
// stream at once and is reported as itself, not as a timeout.
func TestChat_CallerCancelMidStream(t *testing.T) {
	srv := streamtest.New(t, streamtest.Reply{Chunks: streamtest.Spread(0, responsesEvents[:1]...), Stall: true})
	p := NewProvider("k", srv.URL, "", WithRequestTimeout(time.Minute))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start := time.Now()
	_, err := p.Chat(ctx, testID, []Message{{Role: "user", Content: "hi"}}, nil, "gpt-5",
		map[string]any{common.TextDeltaOption: func(string) { cancel() }})
	streamtest.AssertCanceled(t, err, start)
}
