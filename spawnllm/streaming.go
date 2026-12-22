/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package spawnllm

import "go.bison9.com/agent/spawnllm/common"

// TextDeltaOption is the options-map key a caller sets to receive the reply's
// text as it arrives. The value must be a TextDeltaFunc. The API providers
// (openai_compat, openai_responses, anthropic_messages, azure) stream every
// chat call, with or without it; when the key is absent or the value is nil,
// the deltas are simply dropped.
//
//	resp, err := provider.Chat(ctx, msgs, tools, model, map[string]any{
//	    spawnllm.TextDeltaOption: spawnllm.TextDeltaFunc(func(delta string) {
//	        fmt.Print(delta)
//	    }),
//	})
const TextDeltaOption = common.TextDeltaOption

// TextDeltaFunc receives each non-empty assistant text delta in arrival order
// as the stream is consumed. See common.TextDeltaFunc for semantics.
type TextDeltaFunc = common.TextDeltaFunc
