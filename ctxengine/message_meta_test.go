/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package ctxengine

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	cronmsg "go.bison9.com/agent/ctxengine/internal/testcron"
	"go.bison9.com/agent/ctxengine/memory"
	"go.bison9.com/agent/ctxengine/session"
	"go.bison9.com/agent/spawnllm"
)

// The manager can store a message's metadata, and both stores keep it.
var (
	_ MessageMetaAdder  = (*Manager)(nil)
	_ session.MetaAdder = (*session.SQLiteStore)(nil)
	_ session.MetaAdder = (*session.MemoryStore)(nil)
)

// metaOf returns the window's metadata by seq.
func metaOf(stored []memory.StoredMessage) map[int64]map[string]string {
	out := make(map[int64]map[string]string, len(stored))
	for _, sm := range stored {
		out[sm.Seq] = sm.Meta
	}
	return out
}

// Each Add*WithMeta stores its metadata with the message, the plain Adds and
// a nil meta store none, and no request built from the session carries it.
func TestMessageMeta_StoredNeverSent(t *testing.T) {
	ctx := context.Background()
	store, err := session.NewSQLiteStore(t.TempDir())
	noErr(t, err)
	defer func() { noErr(t, store.Close()) }()
	mgr := asManager(t, New("sess", store, WithContextWindow(100000), WithOverheadTokens(0)))
	defer func() { noErr(t, mgr.Close(ctx)) }()

	userMeta := map[string]string{"run": "run-secret-1", "sender": "Alice"}
	replyMeta := map[string]string{"run": "run-secret-1"}
	call := spawnllm.Message{Role: "assistant", Content: "Looking.", ToolCalls: []spawnllm.ToolCall{
		{ID: "c1", Type: "function", Function: &spawnllm.FunctionCall{Name: "f", Arguments: "{}"}},
	}}
	for _, step := range []func() (int64, error){
		func() (int64, error) {
			return mgr.AddUserMessageWithMeta(ctx, spawnllm.Message{Role: "user", Content: "hi"}, userMeta)
		},
		func() (int64, error) { return mgr.AddToolCallMessageWithMeta(ctx, call, replyMeta) },
		func() (int64, error) {
			return mgr.AddToolResult(ctx, spawnllm.Message{Role: "tool", ToolCallID: "c1", Content: "ok"})
		},
		func() (int64, error) {
			return mgr.AddAssistantMessageWithMeta(ctx, spawnllm.Message{Role: "assistant", Content: "Done."}, replyMeta)
		},
		func() (int64, error) {
			return mgr.AddUserMessageWithMeta(ctx, spawnllm.Message{Role: "user", Content: "plain"}, nil)
		},
		func() (int64, error) {
			return mgr.AddAssistantMessage(ctx, spawnllm.Message{Role: "assistant", Content: "Also plain."})
		},
	} {
		if _, serr := step(); serr != nil {
			t.Fatal(serr)
		}
	}

	want := map[int64]map[string]string{1: userMeta, 2: replyMeta, 3: nil, 4: replyMeta, 5: nil, 6: nil}
	if got := metaOf(store.GetHistoryWithSeqs("sess")); !reflect.DeepEqual(got, want) {
		t.Fatalf("meta by seq = %v, want %v", got, want)
	}

	asm, err := mgr.Assemble(ctx, AssembleRequest{})
	noErr(t, err)
	wire, err := json.Marshal(asm.Messages)
	noErr(t, err)
	if strings.Contains(string(wire), "run-secret-1") || len(asm.Messages) < 6 {
		t.Fatalf("assembled request carries the metadata or lost messages: %s", wire)
	}
}

// A compaction keeps the metadata of the messages it retains.
func TestMessageMeta_SurvivesCompaction(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := session.NewSQLiteStore(dir)
	noErr(t, err)
	defer func() { noErr(t, store.Close()) }()
	for i := range 20 {
		role := []string{"user", "assistant"}[i%2]
		_, err := store.AddFullMessageWithMeta("sess", spawnllm.Message{Role: role, Content: strings.Repeat(role[:1], 200)},
			map[string]string{"run": "r" + string(rune('a'+i/2))})
		noErr(t, err)
	}
	llm := &mockLLM{model: "m", responses: []string{validSummaryJSON("goal")}}
	mgr := asManager(t, New("sess", store, WithArchiveDir(dir), WithModelCaller(llm), WithContextWindow(1000),
		WithOverheadTokens(0), WithRetainTokenPercent(20), WithRetainMinMessages(2)))
	defer func() { noErr(t, mgr.Close(ctx)) }()
	noErr(t, mgr.Compact(ctx))

	window := store.GetHistoryWithSeqs("sess")
	if len(window) == 0 || len(window) >= 20 {
		t.Fatalf("window = %d messages, want a shorter tail", len(window))
	}
	for _, sm := range window {
		if want := "r" + string(rune('a'+(sm.Seq-1)/2)); sm.Meta["run"] != want {
			t.Errorf("seq %d meta = %v, want run %s", sm.Seq, sm.Meta, want)
		}
	}
}

// An eviction keeps the metadata of every message, the evicted one included.
func TestMessageMeta_SurvivesEviction(t *testing.T) {
	specs := make([]turnSpec, 0, 12)
	specs = append(specs, turnSpec{tool: "file_read_bytes", id: "r", args: map[string]any{"path": "a.md"}, content: "tiny"})
	for range 11 {
		specs = append(specs, turnSpec{text: "t"})
	}
	history := buildHistory(specs...)
	for i := range history {
		history[i].Meta = map[string]string{"run": "r1"}
	}
	store := session.NewMemory()
	noErr(t, store.SetHistoryWithSeqs("sess", history))
	mgr := asManager(t, New("sess", store, WithContextWindow(0), WithEvictionPolicy(basePolicy())))
	if events := mgr.SweepEvictions(context.Background()); len(events) != 1 {
		t.Fatalf("evictions = %+v, want 1", events)
	}
	for _, sm := range store.GetHistoryWithSeqs("sess") {
		if sm.Meta["run"] != "r1" {
			t.Errorf("seq %d meta = %v, want run r1", sm.Seq, sm.Meta)
		}
		if sm.Role == "tool" && !isEvicted(sm.Content) {
			t.Errorf("tool result not evicted: %q", sm.Content)
		}
	}
}

// A collapsed run of scheduled-job fires is the engine's own text: its anchor
// has none of the first fire's metadata. Messages outside the run keep
// theirs.
func TestMessageMeta_CronAnchorHasNone(t *testing.T) {
	stored := make([]memory.StoredMessage, 0, 9)
	for i := range 4 {
		fire := cronFire(int64(10+2*i), "3f9a1c0d", "09:00", "self-check")
		fire.Meta = map[string]string{"run": "fire"}
		stored = append(stored, fire, storedMsg(int64(11+2*i), "assistant", "No changes."))
	}
	after := storedMsg(18, "user", "Bob here")
	after.Meta = map[string]string{"sender": "Bob"}
	stored = append(stored, after)

	got := collapseRetainedCronRuns(stored, cronmsg.CollapseKey)
	if len(got) != 2 || got[0].Meta != nil || got[1].Meta["sender"] != "Bob" {
		t.Fatalf("collapsed = %+v, want an anchor without meta and Bob's message with his", got)
	}
}
