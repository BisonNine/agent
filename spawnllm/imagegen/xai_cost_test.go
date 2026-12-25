/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package imagegen

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.bison9.com/agent/accounting"
	"go.bison9.com/agent/spawnllm/internal/launch/launchtest"
)

// TestOpenAI_USDTicksCost checks that usage.cost_in_usd_ticks (xAI) is
// returned as CostUSD by Generate and Edit, that a value it cannot use leaves
// the cost unknown without failing the call, and that OpenRouter's
// usage.cost wins when both are present.
func TestOpenAI_USDTicksCost(t *testing.T) {
	tests := []struct {
		name       string
		openRouter bool
		usage      string
		want       *float64
	}{
		{"ticks", false, `,"usage":{"input_tokens":5,"output_tokens":0,"total_tokens":5,"cost_in_usd_ticks":700000000}`, new(0.07)},
		{"no usage", false, ``, nil},
		{"usage without ticks", false, `,"usage":{"total_tokens":5}`, nil},
		{"null", false, `,"usage":{"cost_in_usd_ticks":null}`, nil},
		{"zero", false, `,"usage":{"cost_in_usd_ticks":0}`, nil},
		{"negative", false, `,"usage":{"cost_in_usd_ticks":-5}`, nil},
		{"fraction", false, `,"usage":{"cost_in_usd_ticks":1.5}`, nil},
		{"string", false, `,"usage":{"cost_in_usd_ticks":"123"}`, nil},
		{"object", false, `,"usage":{"cost_in_usd_ticks":{}}`, nil},
		{"usage.cost ignored off OpenRouter", false, `,"usage":{"cost":9,"cost_in_usd_ticks":200000000}`, new(0.02)},
		{"OpenRouter cost wins", true, `,"usage":{"cost":0.04,"cost_in_usd_ticks":200000000}`, new(0.04)},
		{"OpenRouter ticks without cost", true, `,"usage":{"cost_in_usd_ticks":200000000}`, new(0.02)},
		{"OpenRouter null cost", true, `,"usage":{"cost":null,"cost_in_usd_ticks":200000000}`, new(0.02)},
	}
	for _, tt := range tests {
		calls := []struct {
			name string
			run  func(c *OpenAI) (*Result, error)
		}{
			{"generate", func(c *OpenAI) (*Result, error) {
				return c.Generate(context.Background(), testID, generateReq())
			}},
			{"edit", func(c *OpenAI) (*Result, error) {
				return c.Edit(context.Background(), testID, editReq())
			}},
		}
		for _, call := range calls {
			if tt.openRouter && call.name == "edit" {
				continue // /images/edits is not available on OpenRouter
			}
			t.Run(tt.name+"/"+call.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					writeJSON(t, w, http.StatusOK, imagesReply(tt.usage))
				}))
				defer srv.Close()
				c := NewOpenAI(srv.URL, "k")
				if tt.openRouter {
					c = NewOpenAI("https://openrouter.ai/api/v1", "k", WithHTTPClient(redirectClient(t, srv)))
				}
				got, err := call.run(c)
				if err != nil {
					t.Fatalf("call: %v", err)
				}
				if len(got.Images) != 1 {
					t.Errorf("images = %d, want 1", len(got.Images))
				}
				switch {
				case tt.want == nil && got.CostUSD != nil:
					t.Errorf("CostUSD = %v, want nil", *got.CostUSD)
				case tt.want != nil && (got.CostUSD == nil || *got.CostUSD != *tt.want):
					t.Errorf("CostUSD = %v, want %v", got.CostUSD, *tt.want)
				}
			})
		}
	}
}

func TestAccountsUSDTicksCost(t *testing.T) {
	rec := launchtest.Capture(t)
	url, _ := launchtest.Server(t, http.StatusOK, "application/json",
		imagesReply(`,"usage":{"input_tokens":5,"output_tokens":0,"total_tokens":5,"cost_in_usd_ticks":700000000}`))
	if _, err := NewOpenAI(url, "k").Edit(context.Background(), testID, editReq()); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	got := rec.One()
	if cost, ok := got.CostUSD.Value(); !ok || cost != 0.07 || got.CostSource != accounting.CostProvided {
		t.Errorf("cost = %v (known %v, source %q), want 0.07 provided", cost, ok, got.CostSource)
	}
}
