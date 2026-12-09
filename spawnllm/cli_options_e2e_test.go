/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package spawnllm

import (
	"context"
	"strings"
	"testing"

	"go.bison9.com/agent/spawnllm/openai_compat"
)

// stdinCaptureCLI returns a fake CLI that records its stdin (read it with
// seen) and emits the supplied JSON envelope.
func stdinCaptureCLI(t *testing.T, envelopeJSON string) *fakeCLI {
	t.Helper()
	return newFakeCLI(t, fakeCLISpec{Stdout: envelopeJSON + "\n"})
}

// --- Claude CLI ---

func TestClaudeCLI_AppendsFortification_WhenJSONObjectOptionSet(t *testing.T) {
	cli := stdinCaptureCLI(t,
		`{"type":"result","result":"{}","session_id":"t"}`)

	p := NewClaudeCliProvider("", t.TempDir(), nil, nil)
	p.command = cli.command
	p.env = cli.env

	_, err := p.Chat(context.Background(), testID,
		[]Message{{Role: "user", Content: "summarise"}},
		nil, "",
		map[string]any{openai_compat.ResponseFormatJSONObjectOption: true},
	)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	got := cli.seen(t).stdin
	if !strings.Contains(got, JSONObjectFortification) {
		t.Fatalf("claude-cli stdin missing fortification.\n--- got ---\n%s", got)
	}
}

func TestClaudeCLI_NoFortification_WhenOptionUnset(t *testing.T) {
	cli := stdinCaptureCLI(t,
		`{"type":"result","result":"{}","session_id":"t"}`)

	p := NewClaudeCliProvider("", t.TempDir(), nil, nil)
	p.command = cli.command
	p.env = cli.env

	_, err := p.Chat(context.Background(), testID,
		[]Message{{Role: "user", Content: "summarise"}},
		nil, "", nil,
	)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	got := cli.seen(t).stdin
	if strings.Contains(got, "single JSON object") {
		t.Fatalf("claude-cli stdin must not contain fortification when option unset.\n--- got ---\n%s", got)
	}
}

// --- Codex CLI ---

func TestCodexCLI_AppendsFortification_WhenJSONObjectOptionSet(t *testing.T) {
	cli := stdinCaptureCLI(t,
		`{"type":"item.completed","item":{"type":"agent_message","text":"{}"}}
{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`)

	p := NewCodexCliProvider("", t.TempDir(), nil, nil)
	p.command = cli.command
	p.env = cli.env

	_, err := p.Chat(context.Background(), testID,
		[]Message{{Role: "user", Content: "summarise"}},
		nil, "",
		map[string]any{openai_compat.ResponseFormatJSONObjectOption: true},
	)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	got := cli.seen(t).stdin
	if !strings.Contains(got, JSONObjectFortification) {
		t.Fatalf("codex-cli stdin missing fortification.\n--- got ---\n%s", got)
	}
}

// --- Antigravity CLI ---

func TestAntigravityCLI_AppendsFortification_WhenJSONObjectOptionSet(t *testing.T) {
	cli := stdinCaptureCLI(t,
		`{"conversation_id":"t","status":"SUCCESS","response":"{}"}`)

	p := NewAntigravityCliProvider("", t.TempDir(), nil, nil)
	p.command = cli.command
	p.env = cli.env

	_, err := p.Chat(context.Background(), testID,
		[]Message{{Role: "user", Content: "summarise"}},
		nil, "",
		map[string]any{openai_compat.ResponseFormatJSONObjectOption: true},
	)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	got := cli.seen(t).stdin
	if !strings.Contains(got, JSONObjectFortification) {
		t.Fatalf("antigravity-cli stdin missing fortification.\n--- got ---\n%s", got)
	}
}
