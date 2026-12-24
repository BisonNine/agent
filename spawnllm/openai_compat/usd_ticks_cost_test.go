/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package openai_compat

import (
	"context"
	"net/http"
	"testing"

	"go.bison9.com/agent/spawnllm/common"
	"go.bison9.com/agent/spawnllm/internal/launch/launchtest"
)

// xaiUsage is a chat completions usage object in xAI's shape, with extra
// added before the closing brace.
func xaiUsage(extra string) string {
	return `{"prompt_tokens":2038,"completion_tokens":3376,"total_tokens":5414,` +
		`"prompt_tokens_details":{"text_tokens":2038,"audio_tokens":0,"image_tokens":0,"cached_tokens":0},` +
		`"completion_tokens_details":{"reasoning_tokens":0,"audio_tokens":0,"accepted_prediction_tokens":0,"rejected_prediction_tokens":0},` +
		`"num_sources_used":0` + extra + `}`
}

func TestChat_USDTicksCost(t *testing.T) {
	const xai = "https://api.x.ai/v1"
	reply := func(extra string) string {
		return `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":` + xaiUsage(extra) + `}`
	}
	tests := []struct {
		name    string
		apiBase string
		reply   string
		want    *float64
	}{
		{"ticks", xai, reply(`,"cost_in_usd_ticks":412345000`), new(0.0412345)},
		{"ticks from any host", "https://api.example.com/v1", reply(`,"cost_in_usd_ticks":412345000`), new(0.0412345)},
		{"no ticks", xai, reply(""), nil},
		{"zero ticks", xai, reply(`,"cost_in_usd_ticks":0`), nil},
		{"negative ticks", xai, reply(`,"cost_in_usd_ticks":-412345000`), nil},
		{"non-numeric ticks", xai, reply(`,"cost_in_usd_ticks":"412345000"`), nil},
		{"openrouter cost wins", "https://openrouter.ai/api/v1", reply(`,"cost":0.25,"cost_in_usd_ticks":412345000`), new(0.25)},
		{"openrouter ticks without cost", "https://openrouter.ai/api/v1", reply(`,"cost_in_usd_ticks":412345000`), new(0.0412345)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, out := chatVia(t, tt.apiBase, "grok-test", nil, tt.reply)
			assertCost(t, out.Status.CostUSD, tt.want)
		})
	}
}

func TestChat_USDTicksCostStreaming(t *testing.T) {
	sse := func(extra string) string {
		return "data: " + `{"model":"m","choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}` + "\n\n" +
			"data: " + `{"model":"m","choices":[],"usage":` + xaiUsage(extra) + `}` + "\n\n" +
			"data: [DONE]\n\n"
	}
	tests := []struct {
		name string
		body string
		want *float64
	}{
		{"ticks", sse(`,"cost_in_usd_ticks":10000000000`), new(1.0)},
		{"no ticks", sse(""), nil},
		{"zero ticks", sse(`,"cost_in_usd_ticks":0`), nil},
		{"malformed ticks", sse(`,"cost_in_usd_ticks":true`), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := sseServer(t, tt.body, nil)
			defer server.Close()
			p := NewProvider("key", "https://api.x.ai/v1", "")
			p.httpClient = &http.Client{Transport: rerouteTo(server)}
			out, err := p.Chat(t.Context(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "m",
				map[string]any{common.TextDeltaOption: func(string) {}})
			if err != nil {
				t.Fatalf("Chat() error = %v", err)
			}
			assertCost(t, out.Status.CostUSD, tt.want)
		})
	}
}

func TestChatAccountsUSDTicksCost(t *testing.T) {
	rec := launchtest.Capture(t)
	url, _ := launchtest.Server(t, http.StatusOK, "application/json",
		`{"model":"grok-test","choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],"usage":`+
			xaiUsage(`,"cost_in_usd_ticks":412345000`)+`}`)
	if _, err := NewProvider("k", url, "").Chat(context.Background(), testID, hello, nil, "grok-test", nil); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	got := rec.One()
	cost, ok := got.CostUSD.Value()
	if !ok || cost != 0.0412345 {
		t.Errorf("cost_usd = %v (known %v), want 0.0412345", cost, ok)
	}
}
