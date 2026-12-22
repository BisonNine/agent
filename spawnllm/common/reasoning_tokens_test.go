/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package common

import (
	"strings"
	"testing"
)

// reasoningUsageCases are chat-completions usage objects and the output
// tokens each must report. xAI leaves reasoning out of completion_tokens and
// adds it to total_tokens; OpenAI counts it in completion_tokens.
var reasoningUsageCases = []struct {
	name  string
	usage string
	want  int
}{
	{
		name:  "reasoning excluded (xAI)",
		usage: `{"prompt_tokens":1258,"completion_tokens":1,"total_tokens":1317,"completion_tokens_details":{"reasoning_tokens":58}}`,
		want:  59,
	},
	{
		name:  "reasoning included (OpenAI)",
		usage: `{"prompt_tokens":1258,"completion_tokens":59,"total_tokens":1317,"completion_tokens_details":{"reasoning_tokens":58}}`,
		want:  59,
	},
	{
		name:  "no details",
		usage: `{"prompt_tokens":1258,"completion_tokens":1,"total_tokens":1259}`,
		want:  1,
	},
	{
		name:  "zero reasoning tokens",
		usage: `{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"completion_tokens_details":{"reasoning_tokens":0}}`,
		want:  5,
	},
	{
		name:  "zero total",
		usage: `{"prompt_tokens":0,"completion_tokens":1,"total_tokens":0,"completion_tokens_details":{"reasoning_tokens":58}}`,
		want:  1,
	},
	{
		name:  "missing total",
		usage: `{"prompt_tokens":1258,"completion_tokens":1,"completion_tokens_details":{"reasoning_tokens":58}}`,
		want:  1,
	},
	{
		name:  "totals match neither shape",
		usage: `{"prompt_tokens":1258,"completion_tokens":1,"total_tokens":2000,"completion_tokens_details":{"reasoning_tokens":58}}`,
		want:  1,
	},
}

func checkOutputTokens(t *testing.T, out *LLMResponse, want int) {
	t.Helper()
	if out.Status.OutputTokens != want {
		t.Errorf("Status.OutputTokens = %d, want %d", out.Status.OutputTokens, want)
	}
	if !out.Status.Reported.OutputTokens {
		t.Error("Status.Reported.OutputTokens = false, want true")
	}
	if out.Usage == nil || out.Usage.CompletionTokens != want {
		t.Errorf("Usage = %+v, want CompletionTokens %d", out.Usage, want)
	}
}

func TestParseResponse_ReasoningTokensCountedAsOutput(t *testing.T) {
	for _, tc := range reasoningUsageCases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":` + tc.usage + `}`
			out, err := ParseResponse(strings.NewReader(body), nil)
			if err != nil {
				t.Fatalf("ParseResponse: %v", err)
			}
			checkOutputTokens(t, out, tc.want)
		})
	}
}

func TestAccumulateChatStream_ReasoningTokensCountedAsOutput(t *testing.T) {
	for _, tc := range reasoningUsageCases {
		t.Run(tc.name, func(t *testing.T) {
			stream := buildSSE(
				`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`,
				`{"choices":[],"usage":`+tc.usage+`}`,
				`[DONE]`,
			)
			out, _, err := AccumulateChatStream(strings.NewReader(stream), func(string) {}, nil)
			if err != nil {
				t.Fatalf("AccumulateChatStream: %v", err)
			}
			checkOutputTokens(t, out, tc.want)
		})
	}
}
