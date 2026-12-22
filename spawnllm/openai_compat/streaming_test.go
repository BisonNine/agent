/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package openai_compat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.bison9.com/agent/spawnllm/common"
)

// sseServer returns an httptest server that writes the given raw SSE body for
// /chat/completions requests, capturing the decoded request body.
func sseServer(t *testing.T, body string, captured *map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if captured != nil {
			if err := json.NewDecoder(r.Body).Decode(captured); err != nil {
				t.Errorf("decode request: %v", err)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
}

func TestProviderChat_StreamingPlainText(t *testing.T) {
	body := "data: " + `{"model":"gpt-4o","choices":[{"delta":{"content":"Hel"}}]}` + "\n\n" +
		"data: " + `{"model":"gpt-4o","choices":[{"delta":{"content":"lo"},"finish_reason":"stop"}]}` + "\n\n" +
		"data: " + `{"model":"gpt-4o","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}` + "\n\n" +
		"data: [DONE]\n\n"

	var reqBody map[string]any
	server := sseServer(t, body, &reqBody)
	defer server.Close()

	var deltas []string
	p := NewProvider("key", server.URL, "")
	out, err := p.Chat(t.Context(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "gpt-4o",
		map[string]any{common.TextDeltaOption: func(d string) { deltas = append(deltas, d) }})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}

	if reqBody["stream"] != true {
		t.Fatalf("request stream = %v, want true", reqBody["stream"])
	}
	if _, ok := reqBody["stream_options"]; !ok {
		t.Fatalf("expected stream_options with include_usage in request")
	}
	if out.Content != "Hello" {
		t.Fatalf("Content = %q, want Hello", out.Content)
	}
	if strings.Join(deltas, "") != "Hello" {
		t.Fatalf("deltas joined = %q, want Hello", strings.Join(deltas, ""))
	}
	if out.Status == nil || !out.Status.Success {
		t.Fatalf("Status.Success not set: %+v", out.Status)
	}
	if out.Status.BytesReceived == 0 {
		t.Fatalf("BytesReceived not measured")
	}
	if out.Usage == nil || out.Usage.TotalTokens != 3 {
		t.Fatalf("Usage = %+v, want TotalTokens=3", out.Usage)
	}
}

func TestProviderChat_NilCallbackStreamsAndReadsJSONReply(t *testing.T) {
	// A nil callback still asks to stream; an endpoint that answers with a
	// single JSON reply instead is read as one.
	var reqBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"model":"gpt-4o","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()

	p := NewProvider("key", server.URL, "")
	out, err := p.Chat(t.Context(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "gpt-4o",
		map[string]any{common.TextDeltaOption: common.TextDeltaFunc(nil)})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if reqBody["stream"] != true {
		t.Fatalf("request stream = %v, want true", reqBody["stream"])
	}
	if out.Content != "ok" {
		t.Fatalf("Content = %q, want ok", out.Content)
	}
}

func TestProviderChat_StreamingInBandError(t *testing.T) {
	body := "data: " + `{"model":"gpt-4o","choices":[{"delta":{"content":"partial"}}]}` + "\n\n" +
		"data: " + `{"error":{"message":"boom"}}` + "\n\n"

	server := sseServer(t, body, nil)
	defer server.Close()

	var deltas []string
	p := NewProvider("key", server.URL, "")
	out, err := p.Chat(t.Context(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "gpt-4o",
		map[string]any{common.TextDeltaOption: func(d string) { deltas = append(deltas, d) }})
	if err == nil {
		t.Fatalf("expected error from in-band error chunk")
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error = %v, want to contain 'boom'", err)
	}
	if out == nil || out.Status == nil || out.Status.Success {
		t.Fatalf("expected failed status, got %+v", out.Status)
	}
	// Partial content was delivered before the error surfaced.
	if strings.Join(deltas, "") != "partial" {
		t.Fatalf("deltas joined = %q, want partial", strings.Join(deltas, ""))
	}
}

// xAI leaves reasoning out of completion_tokens; the streamed reply's usage
// chunk must still yield output tokens that include it.
func TestProviderChat_StreamingReasoningTokensCountedAsOutput(t *testing.T) {
	body := "data: " + `{"model":"m","choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}` + "\n\n" +
		"data: " + `{"model":"m","choices":[],"usage":{"prompt_tokens":1258,"completion_tokens":1,"total_tokens":1317,` +
		`"completion_tokens_details":{"reasoning_tokens":58}}}` + "\n\n" +
		"data: [DONE]\n\n"
	server := sseServer(t, body, nil)
	defer server.Close()
	p := NewProvider("key", server.URL, "")
	out, err := p.Chat(t.Context(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "m", nil)
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if out.Status.OutputTokens != 59 || out.Usage.CompletionTokens != 59 {
		t.Errorf("OutputTokens = %d, CompletionTokens = %d, want 59", out.Status.OutputTokens, out.Usage.CompletionTokens)
	}
}
