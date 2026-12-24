/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package openai_responses

import (
	"context"
	"net/http"
	"testing"

	"go.bison9.com/agent/spawnllm/common"
	"go.bison9.com/agent/spawnllm/internal/launch/launchtest"
)

// xaiResponse is a completed Responses object in xAI's shape, with extra
// added at the end of its usage.
func xaiResponse(extra string) string {
	return `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],` +
		`"usage":{"input_tokens":2038,"input_tokens_details":{"cached_tokens":0},"output_tokens":18909,` +
		`"output_tokens_details":{"reasoning_tokens":0},"total_tokens":20947,"num_sources_used":0,"num_server_side_tools_used":0` +
		extra + `}}`
}

var ticksCases = []struct {
	name  string
	extra string
	want  *float64
}{
	{"ticks", `,"cost_in_usd_ticks":412345000`, new(0.0412345)},
	{"no ticks", "", nil},
	{"null ticks", `,"cost_in_usd_ticks":null`, nil},
	{"zero ticks", `,"cost_in_usd_ticks":0`, nil},
	{"negative ticks", `,"cost_in_usd_ticks":-1`, nil},
	{"non-numeric ticks", `,"cost_in_usd_ticks":"412345000"`, nil},
}

func assertCost(t *testing.T, got, want *float64) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Fatalf("CostUSD = %v, want nil", *got)
	case want != nil && got == nil:
		t.Fatalf("CostUSD = nil, want %v", *want)
	case want != nil && *got != *want:
		t.Fatalf("CostUSD = %v, want %v", *got, *want)
	}
}

func TestChat_USDTicksCost(t *testing.T) {
	for _, tt := range ticksCases {
		t.Run(tt.name, func(t *testing.T) {
			p, _ := captureServer(t, xaiResponse(tt.extra))
			out, err := p.Chat(context.Background(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "grok-test", nil)
			if err != nil {
				t.Fatalf("Chat error: %v", err)
			}
			if out.Usage == nil || out.Usage.TotalTokens != 20947 {
				t.Fatalf("Usage = %+v, want TotalTokens 20947", out.Usage)
			}
			assertCost(t, out.Status.CostUSD, tt.want)
		})
	}
}

func TestChat_USDTicksCostStreaming(t *testing.T) {
	for _, tt := range ticksCases {
		t.Run(tt.name, func(t *testing.T) {
			body := "data: " + `{"type":"response.output_text.delta","delta":"ok"}` + "\n\n" +
				"data: " + `{"type":"response.completed","response":` + xaiResponse(tt.extra) + `}` + "\n\n"
			srv := sseResponsesServer(t, body, nil)
			p := NewProvider("k", srv.URL, "")
			out, err := p.Chat(context.Background(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "grok-test",
				map[string]any{common.TextDeltaOption: func(string) {}})
			if err != nil {
				t.Fatalf("Chat error: %v", err)
			}
			if out.Usage == nil || out.Usage.TotalTokens != 20947 {
				t.Fatalf("Usage = %+v, want TotalTokens 20947", out.Usage)
			}
			assertCost(t, out.Status.CostUSD, tt.want)
		})
	}
}

func TestChatAccountsUSDTicksCost(t *testing.T) {
	rec := launchtest.Capture(t)
	url, _ := launchtest.Server(t, http.StatusOK, "application/json", xaiResponse(`,"cost_in_usd_ticks":412345000`))
	if _, err := NewProvider("k", url, "").Chat(context.Background(), testID, hello, nil, "grok-test", nil); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	cost, ok := rec.One().CostUSD.Value()
	if !ok || cost != 0.0412345 {
		t.Errorf("cost_usd = %v (known %v), want 0.0412345", cost, ok)
	}
}
