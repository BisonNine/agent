/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package anthropicmessages

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.bison9.com/agent/accounting"
	"go.bison9.com/agent/spawnllm/common"
	"go.bison9.com/agent/spawnllm/internal/launch"
	"go.bison9.com/agent/spawnllm/protocoltypes"
)

type (
	ToolCall               = protocoltypes.ToolCall
	FunctionCall           = protocoltypes.FunctionCall
	LLMResponse            = protocoltypes.LLMResponse
	UsageInfo              = protocoltypes.UsageInfo
	DispatchStatus         = protocoltypes.DispatchStatus
	Message                = protocoltypes.Message
	ToolDefinition         = protocoltypes.ToolDefinition
	ToolFunctionDefinition = protocoltypes.ToolFunctionDefinition
)

const (
	defaultAPIVersion     = "2023-06-01"
	defaultBaseURL        = "https://api.anthropic.com/v1"
	defaultRequestTimeout = 120 * time.Second
)

// Provider implements Anthropic Messages API via HTTP (without SDK).
// It supports custom endpoints that use Anthropic's native message format.
type Provider struct {
	apiKey     string
	apiBase    string
	httpClient *http.Client
	// requestTimeout bounds each wait for data from the server on a chat
	// call (common.WatchIdle), not the whole call.
	requestTimeout time.Duration
	logger         *slog.Logger // the host's logger; nil discards
}

// Option configures a Provider.
type Option func(*Provider)

// WithLogger sets the logger the provider writes to; its records carry the
// attribute component. Without it, or with nil, nothing is logged.
func WithLogger(l *slog.Logger) Option {
	return func(p *Provider) { p.logger = l }
}

// componentLog returns l, the host's logger, tagged with the package's
// component; a nil l gives a logger that discards.
func componentLog(l *slog.Logger) *slog.Logger {
	if l == nil {
		return slog.New(slog.DiscardHandler)
	}
	return l.With("component", "anthropic_messages")
}

// log returns the provider's logger tagged with its component.
func (p *Provider) log() *slog.Logger { return componentLog(p.logger) }

// SupportsThinking implements spawnllm.ThinkingCapable: the "thinking_level"
// option turns on Anthropic adaptive thinking.
func (p *Provider) SupportsThinking() bool { return true }

// SupportsDeferredTools implements spawnllm.DeferredToolsCapable: Claude 4.5
// and later load deferred tools natively (defer_loading, tool_reference).
func (p *Provider) SupportsDeferredTools(model string) bool {
	return common.AnthropicSupportsDeferredTools(model)
}

// NewProvider creates a new Anthropic Messages API provider.
func NewProvider(apiKey, apiBase string, opts ...Option) *Provider {
	return NewProviderWithTimeout(apiKey, apiBase, 0, opts...)
}

// NewProviderWithTimeout creates a provider whose chat calls may go
// timeoutSeconds without data from the server (the wait for the response
// headers and each gap in the streamed reply); 0 or less keeps the default.
// A reply that keeps arriving is not cut off; the caller's context still is.
func NewProviderWithTimeout(apiKey, apiBase string, timeoutSeconds int, opts ...Option) *Provider {
	baseURL := normalizeBaseURL(apiBase)
	timeout := defaultRequestTimeout
	if timeoutSeconds > 0 {
		timeout = time.Duration(timeoutSeconds) * time.Second
	}

	p := &Provider{
		apiKey:         apiKey,
		apiBase:        baseURL,
		httpClient:     &http.Client{},
		requestTimeout: timeout,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

// Chat sends messages to the Anthropic Messages API and returns the
// response.
//
// It checks id first and accounts for the call once (see the accounting
// package): an invalid identity is refused before any request is sent.
func (p *Provider) Chat(
	ctx context.Context,
	id accounting.Identity,
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
) (*LLMResponse, error) {
	ctx, l, err := launch.Begin(ctx, id, launch.Spec{
		Kind:      accounting.KindText,
		Provider:  providerName,
		Transport: accounting.TransportAPI,
		Model:     model,
	})
	if err != nil {
		return nil, err
	}
	resp, err := p.chat(ctx, messages, tools, model, options)
	l.EndChat(resp, err)
	return resp, err
}

// providerName names this provider in accounting records.
const providerName = "anthropic"

// chat is Chat without the identity check and accounting.
func (p *Provider) chat(
	ctx context.Context,
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
) (_ *LLMResponse, err error) {
	if p.apiKey == "" {
		return nil, errors.New("API key not configured")
	}

	// Build request body
	requestBody, err := buildRequestBody(messages, tools, model, options, p.logger)
	if err != nil {
		return nil, fmt.Errorf("building request body: %w", err)
	}

	// Every call streams, so that requestTimeout can bound the wait for data
	// rather than the whole call. The caller's delta callback, when it gave
	// one, receives the text as it arrives; without one the deltas are dropped.
	streamCB, ok := options[common.TextDeltaOption].(common.TextDeltaFunc)
	if !ok || streamCB == nil {
		streamCB = func(string) {}
	}
	requestBody["stream"] = true

	// Serialize to JSON
	jsonBody, err := json.Marshal(requestBody)
	if err != nil {
		return nil, fmt.Errorf("serializing request body: %w", err)
	}

	// Build request URL
	endpointURL, err := url.JoinPath(p.apiBase, "messages")
	if err != nil {
		return nil, fmt.Errorf("building endpoint URL: %w", err)
	}

	reqCtx, watch := common.WatchIdle(ctx, p.requestTimeout)
	defer watch.Stop()
	defer func() { err = watch.Err(err) }()

	// Create HTTP request
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpointURL, bytes.NewReader(jsonBody))
	if err != nil {
		return nil, fmt.Errorf("creating HTTP request: %w", err)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", p.apiKey)
	req.Header.Set("Anthropic-Version", defaultAPIVersion)

	bytesSent := int64(len(jsonBody))

	// Execute request
	start := time.Now()
	resp, err := p.httpClient.Do(req)
	if err != nil {
		elapsed := time.Since(start).Milliseconds()
		return httpErrorResponse(model, "error", elapsed, bytesSent, 0),
			fmt.Errorf("executing HTTP request: %w", err)
	}
	watch.Touch()
	resp.Body = watch.Body(resp.Body)
	launch.HTTPStatus(ctx, resp.StatusCode)
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			p.log().DebugContext(ctx, "closing response body", "error", closeErr.Error())
		}
	}()

	// Streaming reads the body incrementally; the single-shot path below slurps
	// the whole body. The non-200 error mapping is shared: both paths fall
	// through to the status switch after reading the body. A single JSON reply
	// from an endpoint that ignores stream is read as one.
	if resp.StatusCode == http.StatusOK && common.IsEventStream(resp) {
		return p.readStream(resp, streamCB, model, bytesSent, start)
	}

	// Read response body
	body, err := io.ReadAll(resp.Body)
	durationMs := time.Since(start).Milliseconds()
	bytesReceived := int64(len(body))
	if err != nil {
		return httpErrorResponse(model, "error", durationMs, bytesSent, bytesReceived),
			fmt.Errorf("reading response body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		errResp := httpErrorResponse(model, "error", durationMs, bytesSent, bytesReceived)
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return errResp, errors.New("authentication failed (401): check your API key")
		case http.StatusTooManyRequests:
			return errResp, fmt.Errorf("rate limited (429): %s", string(body))
		case http.StatusBadRequest:
			return errResp, fmt.Errorf("bad request (400): %s", string(body))
		case http.StatusNotFound:
			return errResp, fmt.Errorf("endpoint not found (404): %s", string(body))
		case http.StatusInternalServerError:
			return errResp, fmt.Errorf("internal server error (500): %s", string(body))
		case http.StatusServiceUnavailable:
			return errResp, fmt.Errorf("service unavailable (503): %s", string(body))
		default:
			return errResp, fmt.Errorf("API request failed with status %d: %s", resp.StatusCode, string(body))
		}
	}

	out, err := parseResponseBody(body, p.logger)
	if err != nil {
		return httpErrorResponse(model, "parse_error", durationMs, bytesSent, bytesReceived), err
	}
	if out.Status != nil {
		out.Status.DurationMs = durationMs
		out.Status.BytesSent = bytesSent
		out.Status.BytesReceived = bytesReceived
	}
	return out, nil
}

// readStream consumes an Anthropic Messages SSE stream, firing cb for each
// text delta as it arrives, then reconstructs the equivalent non-streaming
// Messages-API response body and runs it through the SAME parseResponseBody the
// single-shot path uses so tool/usage/stop mapping is shared verbatim. Status
// fields are set exactly as the single-shot path sets them. An in-band `error`
// event is mapped to an error (partial text may already have been emitted).
func (p *Provider) readStream(
	resp *http.Response,
	cb common.TextDeltaFunc,
	model string,
	bytesSent int64,
	start time.Time,
) (*LLMResponse, error) {
	counter := &countingReader{r: resp.Body}
	body, streamErr := accumulateMessagesStream(counter, cb, p.logger)
	durationMs := time.Since(start).Milliseconds()
	bytesReceived := counter.n

	if streamErr != nil {
		return httpErrorResponse(model, "error", durationMs, bytesSent, bytesReceived), streamErr
	}

	out, err := parseResponseBody(body, p.logger)
	if err != nil {
		return httpErrorResponse(model, "parse_error", durationMs, bytesSent, bytesReceived), err
	}
	if out.Status != nil {
		out.Status.DurationMs = durationMs
		out.Status.BytesSent = bytesSent
		out.Status.BytesReceived = bytesReceived
	}
	return out, nil
}

// countingReader tracks bytes read so streaming can report BytesReceived.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// streamContentBlock accumulates one content block across SSE events, keyed by
// its stream index. text blocks collect text; tool_use blocks collect the id,
// name, and the input_json_delta fragments that reassemble the arguments JSON.
type streamContentBlock struct {
	typ       string
	text      strings.Builder
	id        string
	name      string
	input     strings.Builder
	thinking  strings.Builder
	signature strings.Builder
	data      string // redacted_thinking payload, complete in content_block_start
}

// accumulateMessagesStream reads an Anthropic Messages SSE stream, firing cb for
// each text_delta, and reconstructs the equivalent non-streaming Messages-API
// JSON body (message_start skeleton + accumulated content blocks + message_delta
// stop_reason/usage). The SSE line framing is reused from common.SSEReader; the
// event/accumulation shape is Anthropic-specific and stays local to this
// package. An `error` event returns a non-nil error. log receives the
// warning for tool call arguments that do not decode (nil discards).
func accumulateMessagesStream(r io.Reader, cb common.TextDeltaFunc, log *slog.Logger) ([]byte, error) {
	sr := common.NewSSEReader(r)

	var (
		model      string
		stopReason string
		usage      usageInfo
		order      []int
		byIndex    = map[int]*streamContentBlock{}
	)

	for {
		payload, ok, err := sr.Next()
		if !ok {
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("reading stream: %w", err)
			}
			break
		}

		var evt messagesStreamEvent
		if err := json.Unmarshal([]byte(payload), &evt); err != nil {
			// Skip framing noise / keep-alives we don't understand.
			continue
		}

		switch evt.Type {
		case "error":
			return nil, fmt.Errorf("stream error: %s", streamEventErrorMessage(evt.Error))
		case "message_start":
			if evt.Message != nil {
				model = evt.Message.Model
				usage = evt.Message.Usage
			}
		case "content_block_start":
			blk := &streamContentBlock{}
			if evt.ContentBlock != nil {
				blk.typ = evt.ContentBlock.Type
				blk.id = evt.ContentBlock.ID
				blk.name = evt.ContentBlock.Name
				blk.data = evt.ContentBlock.Data
			}
			byIndex[evt.Index] = blk
			order = append(order, evt.Index)
		case "content_block_delta":
			blk := byIndex[evt.Index]
			if blk == nil {
				blk = &streamContentBlock{}
				byIndex[evt.Index] = blk
				order = append(order, evt.Index)
			}
			switch evt.Delta.Type {
			case "text_delta":
				if evt.Delta.Text != "" {
					blk.text.WriteString(evt.Delta.Text)
					cb(evt.Delta.Text)
				}
			case "input_json_delta":
				// Tool-call argument fragments accumulate but are NOT surfaced
				// via cb; only assistant text is delivered as deltas.
				blk.input.WriteString(evt.Delta.PartialJSON)
			case "thinking_delta":
				// Reasoning is accumulated for the response, never surfaced as text.
				blk.thinking.WriteString(evt.Delta.Thinking)
			case "signature_delta":
				blk.signature.WriteString(evt.Delta.Signature)
			}
		case "message_delta":
			if evt.Delta.StopReason != "" {
				stopReason = evt.Delta.StopReason
			}
			// message_delta carries the running output token count.
			if evt.Usage != nil && evt.Usage.reported.OutputTokens {
				usage.OutputTokens = evt.Usage.OutputTokens
				usage.reported.OutputTokens = true
			}
		}
	}

	return reconstructMessagesBody(model, stopReason, usage, order, byIndex, log), nil
}

// reconstructMessagesBody assembles a non-streaming Messages-API JSON body from
// the accumulated stream state. The shape mirrors exactly what parseResponseBody
// consumes (content[].{text|tool_use}, stop_reason, model, usage), so no parsing
// is duplicated. Tool call arguments that do not decode are kept under "raw"
// and logged on log, as on the OpenAI-compatible path.
func reconstructMessagesBody(
	model, stopReason string,
	usage usageInfo,
	order []int,
	byIndex map[int]*streamContentBlock,
	log *slog.Logger,
) []byte {
	content := make([]map[string]any, 0, len(order))
	for _, idx := range order {
		blk := byIndex[idx]
		switch blk.typ {
		case "thinking":
			content = append(content, map[string]any{
				"type":      "thinking",
				"thinking":  blk.thinking.String(),
				"signature": blk.signature.String(),
			})
		case "redacted_thinking":
			content = append(content, map[string]any{
				"type": "redacted_thinking",
				"data": blk.data,
			})
		case "tool_use":
			input := common.DecodeToolCallArguments(json.RawMessage(blk.input.String()), blk.name, log)
			content = append(content, map[string]any{
				"type":  "tool_use",
				"id":    blk.id,
				"name":  blk.name,
				"input": input,
			})
		default:
			content = append(content, map[string]any{
				"type": "text",
				"text": blk.text.String(),
			})
		}
	}

	body := map[string]any{
		"type":        "message",
		"role":        "assistant",
		"model":       model,
		"stop_reason": stopReason,
		"content":     content,
		"usage":       usage.wire(),
	}

	out, err := json.Marshal(body)
	if err != nil {
		// A map of plain strings/ints/maps cannot realistically fail to marshal;
		// fall back to a benign empty-content body.
		return []byte(`{"type":"message","content":[]}`)
	}
	return out
}

// messagesStreamEvent is the subset of an Anthropic Messages SSE event we read.
type messagesStreamEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		Model string    `json:"model"`
		Usage usageInfo `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
		Data string `json:"data"`
	} `json:"content_block"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *usageInfo      `json:"usage"`
	Error json.RawMessage `json:"error"`
}

// streamEventErrorMessage extracts a human-readable message from an in-band
// error envelope ({"message":"..."} or a bare string); otherwise the raw JSON.
func streamEventErrorMessage(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "messages stream error"
	}
	var obj struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && obj.Message != "" {
		return obj.Message
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil && s != "" {
		return s
	}
	return string(raw)
}

// httpErrorResponse builds an LLMResponse with a partial DispatchStatus capturing
// whatever byte counts and elapsed time were known when the error fired.
func httpErrorResponse(model, stopReason string, durationMs, bytesSent, bytesReceived int64) *LLMResponse {
	return &LLMResponse{
		Status: &DispatchStatus{
			Success:       false,
			Model:         model,
			StopReason:    stopReason,
			DurationMs:    durationMs,
			BytesSent:     bytesSent,
			BytesReceived: bytesReceived,
		},
	}
}

// GetDefaultModel returns the default model for this provider.
func (p *Provider) GetDefaultModel() string {
	return "claude-sonnet-4.6"
}

// buildRequestBody converts internal message format to Anthropic Messages API format.
func buildRequestBody(
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
	log *slog.Logger,
) (map[string]any, error) {
	// max_tokens is required and guaranteed by agent loop
	maxTokens, ok := asInt(options["max_tokens"])
	if !ok {
		return nil, errors.New("max_tokens is required in options")
	}

	result := map[string]any{
		"model":      model,
		"max_tokens": int64(maxTokens),
		"messages":   []any{},
	}

	// temperature is never sent: current Claude models refuse any value
	// other than the default.
	if temp, ok := options["temperature"]; ok {
		componentLog(log).Debug("temperature not sent to Anthropic",
			"temperature", temp)
	}

	// Adaptive thinking. When it is on, the thinking blocks of earlier
	// assistant turns are sent back.
	thinkingOn := applyThinking(result, options)

	// Deferred tools: sent with defer_loading on a model that supports them,
	// otherwise only those a tool result has referenced are sent, as ordinary
	// tools (common.RequestTools), and tool references go as text.
	native := common.AnthropicSupportsDeferredTools(model)
	if !native {
		tools = common.RequestTools(tools, messages)
	}
	sentTools := toolNames(tools)

	// Process messages
	var systemPrompt string
	var apiMessages []any

	for _, msg := range messages {
		switch msg.Role {
		case "system":
			// Accumulate system messages
			if systemPrompt != "" {
				systemPrompt += "\n\n" + msg.Content
			} else {
				systemPrompt = msg.Content
			}

		case "user":
			if msg.ToolCallID != "" {
				// Tool result message
				apiMessages = append(apiMessages, map[string]any{
					"role":    "user",
					"content": toolResultBlocks(msg, native, sentTools),
				})
			} else {
				// Regular user message
				apiMessages = append(apiMessages, map[string]any{
					"role":    "user",
					"content": msg.Content,
				})
			}

		case "assistant":
			content := []any{}

			// Thinking blocks go first, verbatim (signatures must be unchanged).
			if thinkingOn {
				for _, blk := range msg.AnthropicThinking {
					content = append(content, blk)
				}
			}

			// Add text content if present
			if msg.Content != "" {
				content = append(content, map[string]any{
					"type": "text",
					"text": msg.Content,
				})
			}

			// Add tool_use blocks
			for _, tc := range msg.ToolCalls {
				toolUse := map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  common.ToolCallName(tc),
					"input": common.ToolCallInput(tc, log),
				}
				content = append(content, toolUse)
			}

			apiMessages = append(apiMessages, map[string]any{
				"role":    "assistant",
				"content": content,
			})

		case "tool":
			// Tool result (alternative format)
			apiMessages = append(apiMessages, map[string]any{
				"role":    "user",
				"content": toolResultBlocks(msg, native, sentTools),
			})
		}
	}

	result["messages"] = apiMessages

	// Set system prompt if present
	if systemPrompt != "" {
		result["system"] = systemPrompt
	}

	// Add tools if present
	if len(tools) > 0 {
		result["tools"] = buildTools(tools)
		// Only "none" is sent: leaving tool_choice out is "auto", so the
		// default request stays byte-identical.
		if common.ToolChoice(options) == common.ToolChoiceNone {
			result["tool_choice"] = map[string]any{"type": "none"}
		}
	}

	// Automatic prompt caching: the API puts a breakpoint on the last
	// cacheable block, so each call in a tool loop reads the shared prefix
	// (tools, system, earlier messages) from cache. This path sets no explicit
	// markers, so it can neither exceed the breakpoint limit nor conflict on TTL.
	result["cache_control"] = map[string]any{"type": "ephemeral"}

	return result, nil
}

// applyThinking sets the thinking parameters for options["thinking_level"],
// mapped by common.AnthropicThinking:
//
//	"adaptive"                          → thinking {type: adaptive}
//	"low/medium/high/xhigh/max"         → thinking {type: adaptive} + output_config {effort: <level>}
//	"", "off" or an unknown level       → nothing
//
// It reports whether thinking was sent.
func applyThinking(body map[string]any, options map[string]any) bool {
	level, ok := options["thinking_level"].(string)
	if !ok {
		return false
	}
	effort, on := common.AnthropicThinking(level)
	if !on {
		return false
	}
	body["thinking"] = map[string]any{"type": "adaptive"}
	if effort != "" {
		body["output_config"] = map[string]any{"effort": effort}
	}
	return true
}

// buildTools converts tool definitions to Anthropic format.
func buildTools(tools []ToolDefinition) []any {
	result := make([]any, len(tools))
	for i, tool := range tools {
		toolDef := map[string]any{
			"name":         tool.Function.Name,
			"description":  tool.Function.Description,
			"input_schema": tool.Function.Parameters,
		}
		if common.IsDeferred(tool) {
			toolDef["defer_loading"] = true
		}
		result[i] = toolDef
	}
	return result
}

// toolNames returns the set of tool names in a request's tool list.
func toolNames(tools []ToolDefinition) map[string]bool {
	names := make(map[string]bool, len(tools))
	for _, t := range tools {
		names[t.Function.Name] = true
	}
	return names
}

// toolResultBlocks builds the content of the user message that carries a tool
// result. Its tool references become tool_reference blocks when native is set
// and the tool is in the request (the API refuses a reference to any other);
// the rest, and all of them otherwise, are named in the text. A result with no
// reference blocks is one tool_result block with the plain string content.
// Otherwise the tool_result holds only the tool_reference blocks, because the
// API rejects a tool_result that mixes them with other content, and the text
// follows as a separate text block.
func toolResultBlocks(msg Message, native bool, sentTools map[string]bool) []map[string]any {
	var refs, asText []string
	for _, name := range msg.ToolReferences {
		if native && sentTools[name] {
			refs = append(refs, name)
		} else {
			asText = append(asText, name)
		}
	}
	text := common.WithToolsFound(msg.Content, asText)
	block := map[string]any{
		"type":        "tool_result",
		"tool_use_id": msg.ToolCallID,
	}
	if len(refs) == 0 {
		block["content"] = text
		return []map[string]any{block}
	}
	content := make([]map[string]any, 0, len(refs))
	for _, name := range refs {
		content = append(content, map[string]any{"type": "tool_reference", "tool_name": name})
	}
	block["content"] = content
	blocks := []map[string]any{block}
	if text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	return blocks
}

// parseResponseBody parses Anthropic Messages API response.
func parseResponseBody(body []byte, log *slog.Logger) (*LLMResponse, error) {
	var resp anthropicMessageResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parsing JSON response: %w", err)
	}
	// The same content blocks verbatim, so thinking blocks can be sent back
	// byte for byte.
	var raw struct {
		Content []json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("parsing JSON response: %w", err)
	}

	// Extract content and tool calls
	var content strings.Builder
	var reasoning strings.Builder
	var thinking []json.RawMessage
	toolCalls := make([]ToolCall, 0) // Initialize as empty slice (not nil) for consistent JSON serialization

	for i, block := range resp.Content {
		switch block.Type {
		case "thinking", "redacted_thinking":
			reasoning.WriteString(block.Thinking)
			if i < len(raw.Content) {
				thinking = append(thinking, raw.Content[i])
			}
		case "text":
			content.WriteString(block.Text)
		case "tool_use":
			argsJSON, err := json.Marshal(block.Input)
			if err != nil {
				componentLog(log).Debug("tool_use input is not valid JSON",
					"tool", block.Name, "error", err.Error())
			}
			toolCalls = append(toolCalls, ToolCall{
				ID:        block.ID,
				Name:      block.Name,
				Arguments: block.Input,
				Function: &FunctionCall{
					Name:      block.Name,
					Arguments: string(argsJSON),
				},
			})
		}
	}

	// Map stop_reason
	finishReason := "stop"
	switch resp.StopReason {
	case "tool_use":
		finishReason = "tool_calls"
	case "max_tokens":
		finishReason = "length"
	case "end_turn":
		finishReason = "stop"
	case "stop_sequence":
		finishReason = "stop"
	}

	// input_tokens counts only what follows the last cache breakpoint; the
	// prompt's full size adds the tokens read from and written to the cache.
	promptTokens := resp.Usage.InputTokens + resp.Usage.CacheReadInputTokens + resp.Usage.CacheCreationInputTokens

	status := &DispatchStatus{
		Success:             true,
		Model:               resp.Model,
		NumTurns:            1,
		InputTokens:         int(resp.Usage.InputTokens),
		OutputTokens:        int(resp.Usage.OutputTokens),
		CacheReadTokens:     int(resp.Usage.CacheReadInputTokens),
		CacheCreationTokens: int(resp.Usage.CacheCreationInputTokens),
		StopReason:          resp.StopReason,
		ToolCalls:           len(toolCalls),
		Reported:            resp.Usage.reported,
	}
	status.Reported.ToolCalls = true

	return &LLMResponse{
		Content:           content.String(),
		Reasoning:         reasoning.String(),
		AnthropicThinking: thinking,
		ToolCalls:         toolCalls,
		FinishReason:      finishReason,
		Normal:            finishReason == "stop" || finishReason == "tool_calls",
		Usage: &UsageInfo{
			PromptTokens:     int(promptTokens),
			CompletionTokens: int(resp.Usage.OutputTokens),
			TotalTokens:      int(promptTokens + resp.Usage.OutputTokens),
		},
		Status: status,
	}, nil
}

// normalizeBaseURL ensures the base URL is properly formatted.
// It removes /v1 suffix if present (to avoid duplication) and always appends /v1.
// This handles edge cases like "https://api.example.com/v1/proxy" correctly.
func normalizeBaseURL(apiBase string) string {
	base := strings.TrimSpace(apiBase)
	if base == "" {
		return defaultBaseURL
	}

	// Remove trailing slashes
	base = strings.TrimRight(base, "/")

	// Remove /v1 suffix if present (will be re-added)
	// This prevents duplication for URLs like "https://api.example.com/v1/proxy"
	if before, ok := strings.CutSuffix(base, "/v1"); ok {
		base = before
	}

	// Ensure we don't have an empty string after cutting
	if base == "" {
		return defaultBaseURL
	}

	// Add /v1 suffix (required by Anthropic Messages API)
	return base + "/v1"
}

// Helper functions for type conversion

func asInt(v any) (int, bool) {
	switch val := v.(type) {
	case int:
		return val, true
	case float64:
		return int(val), true
	case int64:
		return int(val), true
	default:
		return 0, false
	}
}

// Anthropic API response structures

type anthropicMessageResponse struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Role       string         `json:"role"`
	Content    []contentBlock `json:"content"`
	StopReason string         `json:"stop_reason"`
	Model      string         `json:"model"`
	Usage      usageInfo      `json:"usage"`
}

type contentBlock struct {
	Type     string         `json:"type"`
	Text     string         `json:"text,omitempty"`
	Thinking string         `json:"thinking,omitempty"`
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name,omitempty"`
	Input    map[string]any `json:"input,omitempty"`
}

type usageInfo struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	// reported marks the counts the JSON carried, so a count the response
	// left out is not taken for a reported zero.
	reported protocoltypes.Reported
}

// UnmarshalJSON decodes the counts and notes which ones were present.
func (u *usageInfo) UnmarshalJSON(b []byte) error {
	type plain usageInfo
	if err := json.Unmarshal(b, (*plain)(u)); err != nil {
		return err
	}
	n := common.ReportedNumbers(b)
	u.reported = protocoltypes.Reported{
		InputTokens:         n["input_tokens"],
		OutputTokens:        n["output_tokens"],
		CacheReadTokens:     n["cache_read_input_tokens"],
		CacheCreationTokens: n["cache_creation_input_tokens"],
	}
	return nil
}

// wire returns the usage object with only the counts that were reported, as
// the API would have sent it.
func (u usageInfo) wire() map[string]any {
	out := map[string]any{}
	if u.reported.InputTokens {
		out["input_tokens"] = u.InputTokens
	}
	if u.reported.OutputTokens {
		out["output_tokens"] = u.OutputTokens
	}
	if u.reported.CacheReadTokens {
		out["cache_read_input_tokens"] = u.CacheReadInputTokens
	}
	if u.reported.CacheCreationTokens {
		out["cache_creation_input_tokens"] = u.CacheCreationInputTokens
	}
	return out
}
