/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package openai_responses

import (
	"context"
	"net/http"
	"net/url"
	"testing"
)

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// chatAgainstHost sends one Chat call as if apiBase were the provider's base
// URL, delivering the request to a local streaming server instead, and
// returns the decoded request body.
func chatAgainstHost(t *testing.T, apiBase string, options map[string]any, opts ...Option) map[string]any {
	t.Helper()
	final := `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`
	var body map[string]any
	srv := sseResponsesServer(t, "data: "+`{"type":"response.completed","response":`+final+`}`+"\n\n", &body)
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}

	p := NewProvider("k", apiBase, "", opts...)
	p.httpClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(r)
	})}
	if _, err := p.Chat(context.Background(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "m", options); err != nil {
		t.Fatalf("Chat error: %v", err)
	}
	if body["stream"] != true {
		t.Errorf("stream = %v, want true", body["stream"])
	}
	return body
}

func TestChat_PromptCacheKeySentToKnownHosts(t *testing.T) {
	for _, base := range []string{
		"https://api.openai.com/v1",
		"https://myresource.openai.azure.com/openai/v1",
		"https://api.x.ai/v1",
		"https://api.grok.com/v1",
	} {
		t.Run(base, func(t *testing.T) {
			body := chatAgainstHost(t, base, map[string]any{"prompt_cache_key": "alice"})
			if body["prompt_cache_key"] != "alice" {
				t.Errorf("prompt_cache_key = %v, want alice", body["prompt_cache_key"])
			}
		})
	}
}

func TestChat_PromptCacheKeyOmitted(t *testing.T) {
	tests := []struct {
		name    string
		apiBase string
		options map[string]any
		opts    []Option
	}{
		{"openrouter", "https://openrouter.ai/api/v1", map[string]any{"prompt_cache_key": "alice"}, nil},
		{"proxy naming xAI in its path", "https://proxy.example.com/api.x.ai/v1", map[string]any{"prompt_cache_key": "alice"}, nil},
		{"lookalike host", "https://api.x.ai.example.com/v1", map[string]any{"prompt_cache_key": "alice"}, nil},
		{"no option", "https://api.x.ai/v1", nil, nil},
		{"empty option", "https://api.x.ai/v1", map[string]any{"prompt_cache_key": ""}, nil},
		{"not a string", "https://api.x.ai/v1", map[string]any{"prompt_cache_key": 7}, nil},
		{
			"dropped by drop_params", "https://api.x.ai/v1",
			map[string]any{"prompt_cache_key": "alice"},
			[]Option{WithDropParams([]string{"prompt_cache_key"})},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := chatAgainstHost(t, tt.apiBase, tt.options, tt.opts...)
			if v, sent := body["prompt_cache_key"]; sent {
				t.Errorf("prompt_cache_key = %v, want it absent", v)
			}
		})
	}
}

func TestAcceptsPromptCacheKeyRejectsUnparsableBase(t *testing.T) {
	if acceptsPromptCacheKey("://bad") {
		t.Error("acceptsPromptCacheKey on an unparsable base = true")
	}
}
