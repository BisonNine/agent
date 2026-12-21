/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package loop

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	"go.bison9.com/agent/spawnllm"
	"go.bison9.com/agent/toolkit"
	"go.bison9.com/agent/toolkit/untrusted"
)

func TestToolResultCap_Bounds(t *testing.T) {
	tests := []struct {
		name   string
		window int
		want   int
	}{
		{"computed from window", 128000, 128000 / 4 * 4}, // 25% of tokens at 4 chars/token
		{"zero window hits floor", 0, toolResultCapFloor},
		{"small window hits floor", 8000, toolResultCapFloor},
		{"huge window hits ceiling", 2_000_000, toolResultCapCeiling},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ToolResultCap(tt.window); got != tt.want {
				t.Fatalf("ToolResultCap(%d) = %d, want %d", tt.window, got, tt.want)
			}
		})
	}
}

func TestCapToolResult_TruncatesWithMarker(t *testing.T) {
	const window = 128000
	limit := ToolResultCap(window)
	content := strings.Repeat("a", limit+1000)

	got := CapToolResult(content, false, window)

	wantMarker := fmt.Sprintf("\n[output truncated: kept %d of %d characters. "+
		"Use the tool's paging/range options or a narrower query to see more.]", limit, len(content))
	if !strings.HasSuffix(got, wantMarker) {
		t.Fatalf("marker missing or wrong; tail=%q", got[len(got)-120:])
	}
	if head := strings.TrimSuffix(got, wantMarker); head != content[:limit] {
		t.Fatalf("head not preserved: len=%d want %d", len(head), limit)
	}
}

func TestCapToolResult_UnderCapUntouched(t *testing.T) {
	content := strings.Repeat("b", ToolResultCap(128000))
	if got := CapToolResult(content, false, 128000); got != content {
		t.Fatal("content at the cap must not be modified")
	}
}

func TestCapToolResult_DoesNotSplitRune(t *testing.T) {
	limit := ToolResultCap(0)
	// A 3-byte rune placed so that the cap lands on its middle byte.
	content := strings.Repeat("x", limit-1) + strings.Repeat("€", 3)
	got := CapToolResult(content, false, 0)
	head, _, found := strings.Cut(got, "\n[output truncated")
	if !found {
		t.Fatalf("no truncation marker in %q", got)
	}
	if !utf8.ValidString(head) {
		t.Fatal("kept head is not valid UTF-8")
	}
	if len(head) != limit-1 {
		t.Fatalf("head len = %d, want %d (rune boundary)", len(head), limit-1)
	}
}

func TestCapToolResult_ErrorTextNeverBelowFourKiB(t *testing.T) {
	// The floor is above the error minimum, so an error at the minimum is
	// untouched for every window size.
	errText := strings.Repeat("e", toolErrorMinChars)
	for _, window := range []int{0, 1, 4000, 128000} {
		if got := CapToolResult(errText, true, window); got != errText {
			t.Fatalf("window %d: error text of %d bytes was truncated", window, len(errText))
		}
	}
	if toolResultCapFloor < toolErrorMinChars {
		t.Fatalf("floor %d below error minimum %d", toolResultCapFloor, toolErrorMinChars)
	}
	// An oversized error is still capped.
	big := strings.Repeat("e", ToolResultCap(0)+1)
	if got := CapToolResult(big, true, 0); !strings.Contains(got, "[output truncated") {
		t.Fatal("oversized error text was not capped")
	}
}

// A wrapped result that is cut keeps its end marker: the kept head of the
// block is closed with its own marker, and the note follows outside it.
func TestCapToolResult_ClosesWrappedBlock(t *testing.T) {
	limit := ToolResultCap(0)
	const prefix = "MCP tool returned error:\n"
	for name, content := range map[string]string{
		"one block":         untrusted.Wrap("the tool trello_search", strings.Repeat("€", limit)),
		"prefix then block": prefix + untrusted.Wrap("the tool trello_search", strings.Repeat("x", limit)),
		"several blocks": untrusted.Wrap("a web page", strings.Repeat("a", limit/2)) + "\n" +
			untrusted.Wrap("a web page", strings.Repeat("b", limit)),
	} {
		t.Run(name, func(t *testing.T) {
			got := CapToolResult(content, name == "prefix then block", 0)
			head, note, found := strings.Cut(got, "\n[output truncated: kept ")
			if !found {
				t.Fatalf("no truncation note; tail=%q", got[len(got)-200:])
			}
			if len(head) > limit || !utf8.ValidString(head) {
				t.Fatalf("head is %d bytes (cap %d), valid UTF-8 %v", len(head), limit, utf8.ValidString(head))
			}
			if !strings.HasPrefix(note, fmt.Sprintf("%d of %d characters.", len(head), len(content))) {
				t.Fatalf("note = %q", note)
			}
			last := head[strings.LastIndex(head, "\n<<<UNTRUSTED_CONTENT id="):]
			block := head[strings.LastIndex(head[:len(head)-len(last)], "\n")+1:]
			if inner, ok := untrusted.Unwrap(block); !ok || inner == "" {
				t.Fatalf("last block is not closed with its own marker:\n%s", head[len(head)-300:])
			}
		})
	}
}

// A failed tool whose error text holds a wrapped block (the tool wrapped
// the remote part itself) reaches the model with the block intact, and
// closed with its own marker when the error is cut to the cap.
func TestToolResultMessage_WrappedErrorText(t *testing.T) {
	e := &engineTurn{spec: engineSpec{log: slog.New(slog.DiscardHandler)}}
	short := "MCP tool returned error:\n" + untrusted.Wrap("the tool trello_search", "denied")
	long := "MCP tool returned error:\n" + untrusted.Wrap("the tool trello_search", strings.Repeat("d", ToolResultCap(0)))
	for name, err := range map[string]error{"short": errors.New(short), "long": errors.New(long)} {
		msg := e.toolResultMessage(toolCallResult{
			tc:     spawnllm.ToolCall{ID: "call-1", Name: "trello_search"},
			result: &toolkit.Result{IsError: true, Err: err},
		})
		head, _, _ := strings.Cut(msg.Content, "\n[output truncated")
		if name == "short" && msg.Content != short {
			t.Errorf("short: content = %q, want the error text as it is", msg.Content)
		}
		if inner, ok := untrusted.Unwrap(strings.TrimPrefix(head, "MCP tool returned error:\n")); !ok || inner == "" {
			t.Errorf("%s: wrapped part is not one closed block: %q", name, head[max(0, len(head)-200):])
		}
	}
}
