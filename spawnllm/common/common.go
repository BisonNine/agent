/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

// Package common provides shared utilities used by multiple LLM provider
// implementations (openai_compat, azure, etc.).
package common

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.bison9.com/agent/spawnllm/protocoltypes"
)

// Re-export protocol types used across providers.
type (
	ToolCall               = protocoltypes.ToolCall
	FunctionCall           = protocoltypes.FunctionCall
	LLMResponse            = protocoltypes.LLMResponse
	UsageInfo              = protocoltypes.UsageInfo
	DispatchStatus         = protocoltypes.DispatchStatus
	Message                = protocoltypes.Message
	ToolDefinition         = protocoltypes.ToolDefinition
	ToolFunctionDefinition = protocoltypes.ToolFunctionDefinition
	ExtraContent           = protocoltypes.ExtraContent
	GoogleExtra            = protocoltypes.GoogleExtra
	ReasoningDetail        = protocoltypes.ReasoningDetail
)

// DefaultRequestTimeout is the request timeout of a provider given none. For
// the streaming providers' chat calls it is the most they wait for data
// (see WatchIdle), not a limit on the whole call.
const DefaultRequestTimeout = 120 * time.Second

// TextDeltaOption is the options-map key under which a caller may supply a
// TextDeltaFunc that receives the reply's text as it arrives. The streaming
// providers (openai_compat, openai_responses, anthropic_messages, azure)
// stream every chat call whether or not one is given; without one the
// deltas are dropped.
const TextDeltaOption = "on_text_delta"

// TextDeltaFunc is invoked with each non-empty assistant text delta as it
// arrives over the stream. It is called synchronously from the provider's
// Chat goroutine in arrival order; implementations must not block for long.
// Only content deltas are delivered — reasoning/thinking deltas are not.
type TextDeltaFunc = func(delta string)

// commonLog returns l, the caller's logger, tagged with the component
// "common"; a nil l gives a logger that discards.
func commonLog(l *slog.Logger) *slog.Logger {
	if l == nil {
		return slog.New(slog.DiscardHandler)
	}
	return l.With("component", "common")
}

// NewHTTPClient creates an *http.Client with an optional proxy and the default
// timeout. An invalid proxy URL is logged as a warning on log and the client
// is returned without a proxy.
func NewHTTPClient(proxy string, log *slog.Logger) *http.Client {
	client := &http.Client{
		Timeout: DefaultRequestTimeout,
	}
	if proxy != "" {
		parsed, err := url.Parse(proxy)
		if err == nil {
			// Preserve http.DefaultTransport settings (TLS, HTTP/2, timeouts, etc.)
			if base, ok := http.DefaultTransport.(*http.Transport); ok {
				tr := base.Clone()
				tr.Proxy = http.ProxyURL(parsed)
				client.Transport = tr
			} else {
				// Fallback: minimal transport if DefaultTransport is not *http.Transport.
				client.Transport = &http.Transport{
					Proxy: http.ProxyURL(parsed),
				}
			}
		} else {
			commonLog(log).Warn("invalid proxy URL",
				"proxy", proxy, "error", err.Error())
		}
	}
	return client
}

// --- Message serialization ---

// openaiMessage is the wire-format message for OpenAI-compatible APIs.
// It mirrors protocoltypes.Message but omits SystemParts, which is an
// internal field that would be unknown to third-party endpoints.
type openaiMessage struct {
	Role             string     `json:"role"`
	Content          string     `json:"content"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
}

// SerializeMessages converts internal Message structs to the OpenAI wire format.
//   - Strips SystemParts (unknown to third-party endpoints)
//   - Converts messages with Media to multipart content format (text + image_url parts)
//   - Preserves ToolCallID, ToolCalls, and ReasoningContent for all messages
//
// log is passed to WireToolCalls.
func SerializeMessages(messages []Message, log *slog.Logger) []any {
	out := make([]any, 0, len(messages))
	for _, m := range messages {
		m.Content = ToolResultText(m)
		if len(m.Media) == 0 {
			out = append(out, openaiMessage{
				Role:             m.Role,
				Content:          m.Content,
				ReasoningContent: m.ReasoningContent,
				ToolCalls:        WireToolCalls(m.ToolCalls, log),
				ToolCallID:       m.ToolCallID,
			})
			continue
		}

		// Multipart content format for messages with media
		parts := make([]map[string]any, 0, 1+len(m.Media))
		if m.Content != "" {
			parts = append(parts, map[string]any{
				"type": "text",
				"text": m.Content,
			})
		}
		for _, mediaURL := range m.Media {
			if strings.HasPrefix(mediaURL, "data:image/") {
				parts = append(parts, map[string]any{
					"type": "image_url",
					"image_url": map[string]any{
						"url": mediaURL,
					},
				})
			}
		}

		msg := map[string]any{
			"role":    m.Role,
			"content": parts,
		}
		if m.ToolCallID != "" {
			msg["tool_call_id"] = m.ToolCallID
		}
		if len(m.ToolCalls) > 0 {
			msg["tool_calls"] = WireToolCalls(m.ToolCalls, log)
		}
		if m.ReasoningContent != "" {
			msg["reasoning_content"] = m.ReasoningContent
		}
		out = append(out, msg)
	}
	return out
}

// --- Response parsing ---

// UncachedInputTokens returns the input tokens neither read from nor written to
// the cache, the meaning of DispatchStatus.InputTokens, from a prompt total
// that includes both (OpenAI's prompt_tokens / input_tokens). It is never
// below 0.
func UncachedInputTokens(total, cacheRead, cacheWrite int) int {
	return max(total-cacheRead-cacheWrite, 0)
}

// usdTicksPerDollar is xAI's unit for usage.cost_in_usd_ticks: 100,000,000
// ticks to the US cent, so 10,000,000,000 to the dollar.
const usdTicksPerDollar = 10_000_000_000

// USDTicksCost returns the cost in US dollars of an xAI usage.cost_in_usd_ticks
// value as the response holds it, or nil when there is none to use: the field
// absent or null, zero, negative, or not an integer. Such values leave the
// cost unknown, as a response without the field does.
func USDTicksCost(raw json.RawMessage) *float64 {
	ticks, err := strconv.ParseInt(string(bytes.TrimSpace(raw)), 10, 64)
	if err != nil || ticks <= 0 {
		return nil
	}
	cost := float64(ticks) / usdTicksPerDollar
	return &cost
}

// ParseOption adjusts how ParseResponse (and the helpers that call it) reads a
// chat completion response.
type ParseOption func(*parseOptions)

type parseOptions struct {
	usageCost bool
	log       *slog.Logger
}

// WithLogger sets the logger the parser warns on about tool call arguments it
// cannot decode. Without it those warnings are discarded.
func WithLogger(l *slog.Logger) ParseOption {
	return func(o *parseOptions) { o.log = l }
}

// WithUsageCost makes the parser set DispatchStatus.CostUSD from the response's
// usage.cost. Only a caller that knows the endpoint reports that field in US
// dollars (OpenRouter) passes it; the field is ignored otherwise.
func WithUsageCost() ParseOption {
	return func(o *parseOptions) { o.usageCost = true }
}

func applyParseOptions(opts []ParseOption) parseOptions {
	var o parseOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// ChatImage is one entry of an assistant message's images array (OpenRouter's
// image output): {"type":"image_url","image_url":{"url":"data:image/png;base64,..."}}.
// Streaming delivers the same entries in delta.images.
type ChatImage struct {
	Type     string `json:"type"`
	ImageURL struct {
		URL string `json:"url"`
	} `json:"image_url"`
}

// ParseResponse parses a JSON chat completion response body into an LLMResponse.
// The returned LLMResponse carries a partial DispatchStatus (Success and DurationMs
// are intentionally left for the caller, which knows the HTTP outcome and wall-clock).
//
// toolNames is the set of tool names advertised on the request. It is used to
// cross-check candidate tool calls recovered from non-standard response shapes
// (notably content-embedded JSON descriptors emitted by some upstream routes).
// A nil or empty set disables the content-sniff promotion.
func ParseResponse(body io.Reader, toolNames map[string]struct{}, opts ...ParseOption) (*LLMResponse, error) {
	o := applyParseOptions(opts)
	var apiResponse struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content          string            `json:"content"`
				ReasoningContent string            `json:"reasoning_content"`
				Reasoning        string            `json:"reasoning"`
				ReasoningDetails []ReasoningDetail `json:"reasoning_details"`
				Images           []ChatImage       `json:"images"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function *struct {
						Name      string          `json:"name"`
						Arguments json.RawMessage `json:"arguments"`
					} `json:"function"`
					ExtraContent *struct {
						Google *struct {
							ThoughtSignature string `json:"thought_signature"`
						} `json:"google"`
					} `json:"extra_content"`
				} `json:"tool_calls"`
				// Legacy OpenAI v0 singular function_call. Still emitted by some
				// upstream routes via OpenRouter. Synthesised into tool_calls below.
				FunctionCall *struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function_call"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		// The counts are pointers so a count the response left out is told
		// from a reported zero (DispatchStatus.Reported).
		Usage *struct {
			PromptTokens     *int `json:"prompt_tokens"`
			CompletionTokens *int `json:"completion_tokens"`
			TotalTokens      int  `json:"total_tokens"`
			// prompt_tokens includes the cached and cache-written tokens (OpenAI
			// semantics, which OpenRouter follows), so these are not added to it.
			PromptTokensDetails *struct {
				CachedTokens     *int `json:"cached_tokens"`
				CacheWriteTokens *int `json:"cache_write_tokens"`
			} `json:"prompt_tokens_details"`
			CompletionTokensDetails *struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
			// Cost is OpenRouter's charge for the request, in credits (US
			// dollars); nil when the response has none.
			Cost *float64 `json:"cost"`
			// CostInUSDTicks is xAI's charge for the request (see
			// USDTicksCost); kept raw so a malformed value does not fail the
			// response.
			CostInUSDTicks json.RawMessage `json:"cost_in_usd_ticks"`
		} `json:"usage"`
	}

	if err := json.NewDecoder(body).Decode(&apiResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	if len(apiResponse.Choices) == 0 {
		return &LLMResponse{
			Content:      "",
			FinishReason: "stop",
			Normal:       false,
			Status: &DispatchStatus{
				Model:    apiResponse.Model,
				NumTurns: 1,
				Reported: protocoltypes.Reported{ToolCalls: true},
			},
		}, nil
	}

	// Walk every choice. We don't currently request n>1, but accumulating across
	// all choices is cheap defence-in-depth: dropping choices[1..] silently has
	// burned us with OpenRouter routes that emit tool calls there.
	//
	// Content handling across multiple choices: take the first non-empty value
	// per field. This matches the prior single-choice semantics exactly when
	// only choices[0] is populated (the common case) and avoids inventing a
	// concatenation policy that downstream may not expect.
	var aggToolCalls []ToolCall
	var aggContent string
	var aggReasoningContent string
	var aggReasoning string
	var aggReasoningDetails []ReasoningDetail
	images := NewImageCollector(apiResponse.Model, o.log)

	for idx, choice := range apiResponse.Choices {
		for _, img := range choice.Message.Images {
			images.AddURL(img.ImageURL.URL)
		}
		toolCalls := make([]ToolCall, 0, len(choice.Message.ToolCalls))
		for _, tc := range choice.Message.ToolCalls {
			arguments := make(map[string]any)
			name := ""

			// Extract thought_signature from Gemini/Google-specific extra content
			thoughtSignature := ""
			if tc.ExtraContent != nil && tc.ExtraContent.Google != nil {
				thoughtSignature = tc.ExtraContent.Google.ThoughtSignature
			}

			if tc.Function != nil {
				name = tc.Function.Name
				arguments = DecodeToolCallArguments(tc.Function.Arguments, name, o.log)
			}

			toolCall := ToolCall{
				ID:               tc.ID,
				Name:             name,
				Arguments:        arguments,
				ThoughtSignature: thoughtSignature,
			}

			if thoughtSignature != "" {
				toolCall.ExtraContent = &ExtraContent{
					Google: &GoogleExtra{
						ThoughtSignature: thoughtSignature,
					},
				}
			}

			toolCalls = append(toolCalls, toolCall)
		}

		// Fix A: synthesise a tool call from legacy singular function_call.
		// Only fires when tool_calls is empty AND function_call is present.
		// Downstream must not be able to distinguish this from a real
		// tool_calls[0] entry, so Name/Arguments are populated identically.
		if len(toolCalls) == 0 && choice.Message.FunctionCall != nil &&
			choice.Message.FunctionCall.Name != "" {
			fc := choice.Message.FunctionCall
			args := make(map[string]any)
			if strings.TrimSpace(fc.Arguments) != "" {
				if err := json.Unmarshal([]byte(fc.Arguments), &args); err != nil {
					commonLog(o.log).Warn("function_call arguments decode failed",
						"name", fc.Name, "error", err.Error())
					args = map[string]any{"raw": fc.Arguments}
				}
			}
			toolCalls = append(toolCalls, ToolCall{
				ID:        fmt.Sprintf("call_func_%d", idx),
				Name:      fc.Name,
				Arguments: args,
			})
		}

		// Fix B: strict content-sniff fallback. Only fires when both tool_calls
		// and function_call are empty AND content is non-empty. The candidate
		// tool name MUST appear in toolNames; any miss rejects the entire batch.
		// On success, clear content (the inline JSON IS the content).
		content := choice.Message.Content
		if len(toolCalls) == 0 && choice.Message.FunctionCall == nil && content != "" {
			if sniffed, ok := sniffContentToolCalls(content, toolNames, idx); ok {
				toolCalls = sniffed
				content = ""
			}
		}

		aggToolCalls = append(aggToolCalls, toolCalls...)
		if aggContent == "" {
			aggContent = content
		}
		if aggReasoningContent == "" {
			aggReasoningContent = choice.Message.ReasoningContent
		}
		if aggReasoning == "" {
			aggReasoning = choice.Message.Reasoning
		}
		if len(aggReasoningDetails) == 0 {
			aggReasoningDetails = choice.Message.ReasoningDetails
		}
	}

	choice0 := apiResponse.Choices[0]

	var usage *UsageInfo
	status := &DispatchStatus{
		Model:      apiResponse.Model,
		NumTurns:   1,
		StopReason: choice0.FinishReason,
		ToolCalls:  len(aggToolCalls),
		Reported:   protocoltypes.Reported{ToolCalls: true},
	}
	if u := apiResponse.Usage; u != nil {
		promptTokens, promptOK := ReportedCount(u.PromptTokens)
		status.OutputTokens, status.Reported.OutputTokens = ReportedCount(u.CompletionTokens)
		// OpenAI's completion_tokens includes the reasoning tokens; xAI's
		// does not, and adds them to total_tokens separately. Reasoning is
		// billed as output, so when the totals show it was left out, count it.
		if d := u.CompletionTokensDetails; d != nil && d.ReasoningTokens > 0 &&
			status.Reported.OutputTokens && u.TotalTokens > 0 &&
			promptTokens+status.OutputTokens+d.ReasoningTokens == u.TotalTokens {
			status.OutputTokens += d.ReasoningTokens
		}
		usage = &UsageInfo{
			PromptTokens:     promptTokens,
			CompletionTokens: status.OutputTokens,
			TotalTokens:      u.TotalTokens,
		}
		if d := u.PromptTokensDetails; d != nil {
			status.CacheReadTokens, status.Reported.CacheReadTokens = ReportedCount(d.CachedTokens)
			status.CacheCreationTokens, status.Reported.CacheCreationTokens = ReportedCount(d.CacheWriteTokens)
		}
		status.InputTokens = UncachedInputTokens(promptTokens,
			status.CacheReadTokens, status.CacheCreationTokens)
		status.Reported.InputTokens = promptOK
		// OpenRouter's usage.cost, where it is read, is what the request was
		// charged, so it wins over cost_in_usd_ticks.
		if o.usageCost && apiResponse.Usage.Cost != nil {
			cost := *apiResponse.Usage.Cost
			status.CostUSD = &cost
		} else {
			status.CostUSD = USDTicksCost(u.CostInUSDTicks)
		}
	}

	return &LLMResponse{
		Content:          SanitizeModelContent(aggContent),
		ReasoningContent: aggReasoningContent,
		Reasoning:        aggReasoning,
		ReasoningDetails: aggReasoningDetails,
		ToolCalls:        aggToolCalls,
		Images:           images.Images(),
		FinishReason:     choice0.FinishReason,
		Normal:           choice0.FinishReason == "stop" || choice0.FinishReason == "tool_calls",
		Usage:            usage,
		Status:           status,
	}, nil
}

// sniffContentToolCalls attempts to recover tool calls from a response whose
// upstream emitted them as a JSON descriptor inside the assistant message
// content (observed with Llama-derived routes via OpenRouter). The sniff is
// strict: every candidate's name must appear in toolNames; any miss rejects
// the entire batch so partial recoveries cannot promote one call and leak the
// rest as text. A nil/empty toolNames disables the sniff entirely.
//
// Accepted shapes:
//   - {"type":"function","name":"<str>","parameters":<obj>}
//   - {"type":"function","name":"<str>","arguments":<obj-or-string>}
//   - [<obj>, <obj>, ...] of the above
//
// Trailing junk after the JSON value is tolerated (json.Decoder stops at the
// first complete value), because some upstreams append framing tokens like
// `<|header_start|>assistant<|header_end|>`. Trade-off: a stray well-formed
// descriptor inside otherwise-plain text *could* misfire, but the name cross-
// check is the load-bearing guard against that.
func sniffContentToolCalls(content string, toolNames map[string]struct{}, choiceIdx int) ([]ToolCall, bool) {
	if len(toolNames) == 0 {
		return nil, false
	}
	trimmed := strings.TrimLeft(content, " \t\r\n")
	if trimmed == "" {
		return nil, false
	}
	// Require a JSON value at the start; otherwise plain prose with embedded
	// JSON wouldn't be confused for a tool call.
	if trimmed[0] != '{' && trimmed[0] != '[' {
		return nil, false
	}

	dec := json.NewDecoder(strings.NewReader(trimmed))
	var raw any
	if err := dec.Decode(&raw); err != nil {
		return nil, false
	}

	var candidates []map[string]any
	switch v := raw.(type) {
	case map[string]any:
		candidates = []map[string]any{v}
	case []any:
		if len(v) == 0 {
			return nil, false
		}
		candidates = make([]map[string]any, 0, len(v))
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			candidates = append(candidates, m)
		}
	default:
		return nil, false
	}

	out := make([]ToolCall, 0, len(candidates))
	for i, c := range candidates {
		if typ, ok := c["type"].(string); !ok || typ != "function" {
			return nil, false
		}
		name, ok := c["name"].(string)
		if !ok || name == "" {
			return nil, false
		}
		if _, ok := toolNames[name]; !ok {
			return nil, false
		}
		var args map[string]any
		if p, ok := c["parameters"]; ok {
			args = coerceSniffArgs(p)
		} else if a, ok := c["arguments"]; ok {
			args = coerceSniffArgs(a)
		} else {
			args = map[string]any{}
		}
		out = append(out, ToolCall{
			ID:        fmt.Sprintf("call_sniff_%d_%d", choiceIdx, i),
			Name:      name,
			Arguments: args,
		})
	}
	return out, true
}

func coerceSniffArgs(v any) map[string]any {
	switch val := v.(type) {
	case map[string]any:
		return val
	case string:
		m := map[string]any{}
		if strings.TrimSpace(val) == "" {
			return m
		}
		if err := json.Unmarshal([]byte(val), &m); err != nil {
			return map[string]any{"raw": val}
		}
		return m
	default:
		return map[string]any{}
	}
}

// DecodeToolCallArguments decodes a tool call's arguments from raw JSON.
// Arguments that do not decode are kept under "raw" and logged as a warning
// on log (nil discards).
func DecodeToolCallArguments(raw json.RawMessage, name string, log *slog.Logger) map[string]any {
	arguments := make(map[string]any)
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return arguments
	}

	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		commonLog(log).Warn("failed to decode tool call arguments payload",
			"name", name, "error", err.Error())
		arguments["raw"] = string(raw)
		return arguments
	}

	switch v := decoded.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return arguments
		}
		if err := json.Unmarshal([]byte(v), &arguments); err != nil {
			commonLog(log).Warn("failed to decode tool call arguments",
				"name", name, "error", err.Error())
			arguments["raw"] = v
		}
		return arguments
	case map[string]any:
		return v
	default:
		commonLog(log).Warn("unsupported tool call arguments type",
			"name", name, "type", fmt.Sprintf("%T", decoded))
		arguments["raw"] = string(raw)
		return arguments
	}
}

// --- HTTP response helpers ---

// HTTPStatusError wraps a non-2xx HTTP response so the fallback classifier can
// extract the status code and any Retry-After hint without re-parsing the
// formatted error string. Error() preserves the historical message shape (used
// in logs and existing tests).
type HTTPStatusError struct {
	StatusCode  int
	APIBase     string
	BodyPreview string
	RetryAfter  time.Duration // 0 if absent or unparsable
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf(
		"API request failed:\n  Status: %d\n  Body:   %s",
		e.StatusCode,
		e.BodyPreview,
	)
}

// HandleErrorResponse reads a non-200 response body and returns an appropriate error.
// Status errors are returned as *HTTPStatusError so the classifier can read the
// status code and Retry-After header structurally; HTML responses use the
// existing HTML wrapper.
//
// The read cap is 1024 bytes (was 256) so we can capture the JSON billing
// envelope intact — OpenRouter's billing_url field and OpenAI's
// error.code/error.type fields would otherwise truncate mid-value, leaving
// the classifier unable to distinguish credits-exhausted from rate-limit.
func HandleErrorResponse(resp *http.Response, apiBase string) error {
	contentType := resp.Header.Get("Content-Type")
	// A failed read still yields the status and Retry-After, which is what
	// the classifier needs most, with whatever part of the body was read.
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if readErr == nil && LooksLikeHTML(body, contentType) {
		return WrapHTMLResponseError(resp.StatusCode, body, contentType, apiBase)
	}
	return &HTTPStatusError{
		StatusCode:  resp.StatusCode,
		APIBase:     apiBase,
		BodyPreview: ResponsePreview(body, 1024),
		RetryAfter:  ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
	}
}

// ParseRetryAfter parses an HTTP Retry-After header per RFC 7231:
// either a number of seconds (delta-seconds) or an HTTP-date. Returns 0
// when the value is empty, unparsable, or non-positive.
func ParseRetryAfter(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	// delta-seconds (may be a float for some servers).
	if secs, err := strconv.ParseFloat(raw, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs * float64(time.Second))
	}
	// HTTP-date.
	if t, err := http.ParseTime(raw); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

// ReadAndParseResponse peeks at the response body to detect HTML errors,
// then parses the JSON response into an LLMResponse. toolNames is forwarded
// to ParseResponse for the content-sniff cross-check.
func ReadAndParseResponse(resp *http.Response, apiBase string, toolNames map[string]struct{}, opts ...ParseOption) (*LLMResponse, error) {
	out, _, err := ReadParseAndMeasure(resp, apiBase, toolNames, opts...)
	return out, err
}

// ReadParseAndMeasure is like ReadAndParseResponse but also returns the raw
// response-body length so callers can fill DispatchStatus.BytesReceived. The
// underlying reader is streamed (mirroring ReadAndParseResponse's prior
// behaviour) so endpoints that close mid-trailer after a complete JSON object
// still parse successfully.
var (
	// deepseekTokenBalanced matches DeepSeek special tokens delimited by the
	// fullwidth vertical bar (U+FF5C), e.g. <｜tool▁calls▁begin｜> or <｜DSML｜…｜>.
	deepseekTokenBalanced = regexp.MustCompile(`<\x{FF5C}[^<>]*?\x{FF5C}>`)
	// deepseekTokenDangling matches an unterminated opener a model leaks as plain
	// text, e.g. a bare "<｜DSML｜function_calls" with no closing "｜>".
	deepseekTokenDangling = regexp.MustCompile(`<\x{FF5C}[^\n<>]*`)
)

// SanitizeModelContent strips provider special tokens — notably DeepSeek's
// fullwidth-bar tool-call delimiters — that some models leak into message
// content instead of emitting them as structured tool calls. Without this they
// surface as literal noise (e.g. "<｜DSML｜function_calls") in the chat. The guard
// keeps the common (no-token) path allocation-free.
func SanitizeModelContent(s string) string {
	if !strings.Contains(s, "<｜") {
		return s
	}
	s = deepseekTokenBalanced.ReplaceAllString(s, "")
	s = deepseekTokenDangling.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func ReadParseAndMeasure(resp *http.Response, apiBase string, toolNames map[string]struct{}, opts ...ParseOption) (*LLMResponse, int64, error) {
	contentType := resp.Header.Get("Content-Type")
	counter := &readCounter{r: resp.Body}
	reader := bufio.NewReader(counter)
	prefix, err := reader.Peek(256)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return nil, counter.n, fmt.Errorf("failed to inspect response: %w", err)
	}
	if LooksLikeHTML(prefix, contentType) {
		return nil, counter.n, WrapHTMLResponseError(resp.StatusCode, prefix, contentType, apiBase)
	}
	out, err := ParseResponse(reader, toolNames, opts...)
	if err != nil {
		return nil, counter.n, fmt.Errorf("failed to parse JSON response: %w", err)
	}
	return out, counter.n, nil
}

// ToolNameSet returns a name set built from a list of tool definitions,
// suitable for passing to ParseResponse/ReadAndParseResponse for the strict
// content-sniff cross-check.
func ToolNameSet(tools []ToolDefinition) map[string]struct{} {
	if len(tools) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(tools))
	for _, t := range tools {
		if t.Function.Name != "" {
			set[t.Function.Name] = struct{}{}
		}
	}
	return set
}

// readCounter wraps an io.Reader and tracks the cumulative byte count read.
type readCounter struct {
	r io.Reader
	n int64
}

func (c *readCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// LooksLikeHTML checks if the response body appears to be HTML.
func LooksLikeHTML(body []byte, contentType string) bool {
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	if strings.Contains(contentType, "text/html") || strings.Contains(contentType, "application/xhtml+xml") {
		return true
	}
	prefix := bytes.ToLower(leadingTrimmedPrefix(body, 128))
	return bytes.HasPrefix(prefix, []byte("<!doctype html")) ||
		bytes.HasPrefix(prefix, []byte("<html")) ||
		bytes.HasPrefix(prefix, []byte("<head")) ||
		bytes.HasPrefix(prefix, []byte("<body"))
}

// WrapHTMLResponseError creates a descriptive error for HTML responses.
func WrapHTMLResponseError(statusCode int, body []byte, contentType, apiBase string) error {
	respPreview := ResponsePreview(body, 128)
	return fmt.Errorf(
		"API request failed: %s returned HTML instead of JSON (content-type: %s); check api_base or proxy configuration.\n  Status: %d\n  Body:   %s",
		apiBase,
		contentType,
		statusCode,
		respPreview,
	)
}

// ResponsePreview returns a truncated preview of response body for error messages.
func ResponsePreview(body []byte, maxLen int) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return "<empty>"
	}
	if len(trimmed) <= maxLen {
		return string(trimmed)
	}
	return string(trimmed[:maxLen]) + "..."
}

func leadingTrimmedPrefix(body []byte, maxLen int) []byte {
	i := 0
	for i < len(body) {
		switch body[i] {
		case ' ', '\t', '\n', '\r', '\f', '\v':
			i++
		default:
			end := min(i+maxLen, len(body))
			return body[i:end]
		}
	}
	return nil
}

// --- Numeric helpers ---

// AsInt converts various numeric types to int.
func AsInt(v any) (int, bool) {
	switch val := v.(type) {
	case int:
		return val, true
	case int64:
		return int(val), true
	case float64:
		return int(val), true
	case float32:
		return int(val), true
	default:
		return 0, false
	}
}

// AsFloat converts various numeric types to float64.
func AsFloat(v any) (float64, bool) {
	switch val := v.(type) {
	case float64:
		return val, true
	case float32:
		return float64(val), true
	case int:
		return float64(val), true
	case int64:
		return float64(val), true
	default:
		return 0, false
	}
}

// ReportedNumbers returns the names of the fields of the JSON object b whose
// value is a number, so a count reported as zero can be told from one that
// was never reported. It returns nil when b is not a JSON object.
func ReportedNumbers(b []byte) map[string]bool {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil
	}
	out := make(map[string]bool, len(fields))
	for name, raw := range fields {
		raw = bytes.TrimSpace(raw)
		if len(raw) > 0 && (raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9')) {
			out[name] = true
		}
	}
	return out
}

// ReportedCount returns *p and true, or 0 and false when p is nil: a count
// the response did not report, which is not a reported zero.
func ReportedCount(p *int) (int, bool) {
	if p == nil {
		return 0, false
	}
	return *p, true
}

// IsOpenAIHost reports whether apiBase's host is OpenAI's own API
// (api.openai.com) or Azure OpenAI (*.openai.azure.com). It matches the parsed
// hostname, so a proxy whose path mentions either does not match.
func IsOpenAIHost(apiBase string) bool {
	u, err := url.Parse(apiBase)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return host == "api.openai.com" || strings.HasSuffix(host, ".openai.azure.com")
}
