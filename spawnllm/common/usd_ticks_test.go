/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package common

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUSDTicksCost(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want *float64
	}{
		{"one dollar", "10000000000", new(1.0)},
		{"one cent", "100000000", new(0.01)},
		{"one tick", "1", new(1e-10)},
		{"typical call", "123456789", new(0.0123456789)},
		{"spaces around", " 25000000 ", new(0.0025)},
		{"absent", "", nil},
		{"null", "null", nil},
		{"zero", "0", nil},
		{"negative", "-5", nil},
		{"fraction", "1.5", nil},
		{"exponent", "1e9", nil},
		{"string", `"123"`, nil},
		{"object", `{}`, nil},
		{"overflows int64", "99999999999999999999", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := USDTicksCost(json.RawMessage(tt.raw))
			switch {
			case tt.want == nil && got != nil:
				t.Fatalf("USDTicksCost(%q) = %v, want nil", tt.raw, *got)
			case tt.want != nil && got == nil:
				t.Fatalf("USDTicksCost(%q) = nil, want %v", tt.raw, *tt.want)
			case tt.want != nil && *got != *tt.want:
				t.Fatalf("USDTicksCost(%q) = %v, want %v", tt.raw, *got, *tt.want)
			}
		})
	}
}

func TestParseResponseUSDTicksCost(t *testing.T) {
	body := func(usageExtra string) string {
		return `{"model":"grok-test","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":2038,"completion_tokens":3376,"total_tokens":5414` + usageExtra + `}}`
	}
	tests := []struct {
		name  string
		body  string
		opts  []ParseOption
		want  *float64
		wantT int
	}{
		{"ticks read", body(`,"cost_in_usd_ticks":412345000`), nil, new(0.0412345), 5414},
		{"no ticks", body(""), nil, nil, 5414},
		{"zero ticks", body(`,"cost_in_usd_ticks":0`), nil, nil, 5414},
		{"negative ticks", body(`,"cost_in_usd_ticks":-1`), nil, nil, 5414},
		{"non-numeric ticks", body(`,"cost_in_usd_ticks":"lots"`), nil, nil, 5414},
		{"usage.cost ignored without the option, ticks read", body(`,"cost":0.5,"cost_in_usd_ticks":10000000000`), nil, new(1.0), 5414},
		{"usage.cost wins with the option", body(`,"cost":0.5,"cost_in_usd_ticks":10000000000`), []ParseOption{WithUsageCost()}, new(0.5), 5414},
		{"ticks used when usage.cost absent", body(`,"cost_in_usd_ticks":10000000000`), []ParseOption{WithUsageCost()}, new(1.0), 5414},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := ParseResponse(strings.NewReader(tt.body), nil, tt.opts...)
			if err != nil {
				t.Fatalf("ParseResponse: %v", err)
			}
			if out.Usage == nil || out.Usage.TotalTokens != tt.wantT {
				t.Fatalf("Usage = %+v, want TotalTokens %d (the rest of usage still read)", out.Usage, tt.wantT)
			}
			got := out.Status.CostUSD
			switch {
			case tt.want == nil && got != nil:
				t.Fatalf("CostUSD = %v, want nil", *got)
			case tt.want != nil && got == nil:
				t.Fatalf("CostUSD = nil, want %v", *tt.want)
			case tt.want != nil && *got != *tt.want:
				t.Fatalf("CostUSD = %v, want %v", *got, *tt.want)
			}
		})
	}
}
