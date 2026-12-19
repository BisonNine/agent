/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package loop

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.bison9.com/agent/hook"
	"go.bison9.com/agent/models/modelstest"
	"go.bison9.com/agent/spawnllm"
	"go.bison9.com/agent/toolkit"
)

// The tools a result references (a discovery search's hits) reach the tool
// message the engine stores and sends next, so spawnllm loads their
// deferred definitions for the rest of the conversation.
func TestEngine_ToolReferencesReachTheToolMessage(t *testing.T) {
	p := modelstest.New().Script("alice-wire", callStep(toolCall("c1", "find_tools", nil)), modelstest.Reply("done"))
	clk := newFake()
	_, chain := testChain(t, clk, engineModel{name: "Alice Model", wire: "alice-wire", client: p})
	f := newEngineFixture(t, chain, clk)
	refs := []string{"bob_search", "bob_fetch"}
	f.tool("find_tools", func(context.Context, map[string]any) *toolkit.Result {
		return &toolkit.Result{ForLLM: "found 2 tools", ToolReferences: refs}
	})

	if _, _, err := f.run(t); err != nil {
		t.Fatal(err)
	}
	var stored int
	for _, m := range f.cm.stored {
		if m.Role == "tool" {
			stored++
			if m.ToolCallID != "c1" || !slices.Equal(m.ToolReferences, refs) {
				t.Fatalf("stored tool message = %+v, want call c1 with references %v", m, refs)
			}
		}
	}
	if stored != 1 {
		t.Fatalf("stored %d tool messages, want 1", stored)
	}
	calls := p.Calls()
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}
	i := slices.IndexFunc(calls[1].Messages, func(m spawnllm.Message) bool { return m.Role == "tool" })
	if i < 0 || !slices.Equal(calls[1].Messages[i].ToolReferences, refs) {
		t.Fatalf("sent messages = %+v, want the tool message with references %v", calls[1].Messages, refs)
	}
}

// A call of an exclusive tool starts only after every earlier call of its
// batch has ended, and no later call starts until it has ended; the calls
// that are not exclusive run beside each other.
func TestEngine_ExclusiveToolRunsAloneInCallOrder(t *testing.T) {
	p := modelstest.New().Script("alice-wire",
		callStep(
			toolCall("c1", "read", nil), toolCall("c2", "read", nil),
			toolCall("c3", "write", map[string]any{"n": "1"}),
			toolCall("c4", "read", nil),
			toolCall("c5", "write", map[string]any{"n": "2"}),
		),
		modelstest.Reply("done"))
	clk := newFake()
	_, chain := testChain(t, clk, engineModel{name: "Alice Model", wire: "alice-wire", client: p})
	f := newEngineFixture(t, chain, clk)
	f.env.exclusive = map[string]bool{"write": true}

	var mu sync.Mutex
	active := 0
	var order []string
	var overlap []string
	// The first two reads meet before either returns: they ran in parallel.
	met := make(chan struct{})
	var meet sync.WaitGroup
	meet.Add(2)
	go func() { meet.Wait(); close(met) }()
	reads := 0
	f.tool("read", func(context.Context, map[string]any) *toolkit.Result {
		mu.Lock()
		reads++
		n := reads
		active++
		order = append(order, "read")
		mu.Unlock()
		if n <= 2 {
			meet.Done()
			select {
			case <-met:
			case <-time.After(5 * time.Second):
				t.Error("the two leading reads did not run in parallel")
			}
		}
		mu.Lock()
		active--
		mu.Unlock()
		return toolkit.SilentResult("read")
	})
	f.tool("write", func(_ context.Context, args map[string]any) *toolkit.Result {
		n := fmt.Sprint(args["n"])
		mu.Lock()
		if active != 0 {
			overlap = append(overlap, "write "+n)
		}
		active++
		order = append(order, "write "+n)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		active--
		mu.Unlock()
		return toolkit.SilentResult("wrote " + n)
	})

	if _, _, err := f.run(t); err != nil {
		t.Fatal(err)
	}
	if len(overlap) != 0 {
		t.Fatalf("exclusive calls overlapped another call: %v", overlap)
	}
	want := []string{"read", "read", "write 1", "read", "write 2"}
	if !slices.Equal(order, want) {
		t.Fatalf("calls started in order %v, want %v", order, want)
	}
	var results []string
	for _, m := range f.cm.stored {
		if m.Role == "tool" {
			results = append(results, m.ToolCallID+"="+m.Content)
		}
	}
	wantResults := []string{"c1=read", "c2=read", "c3=wrote 1", "c4=read", "c5=wrote 2"}
	if !slices.Equal(results, wantResults) {
		t.Fatalf("stored results = %v, want %v", results, wantResults)
	}
}

// A call still waiting its turn behind an exclusive call when the turn is
// stopped is never run: it ends with the interrupted result, so the
// transcript holds a result for it.
func TestEngine_QueuedCallIsNotRunAfterTheTurnIsStopped(t *testing.T) {
	p := modelstest.New().Script("alice-wire",
		callStep(toolCall("c1", "write", nil), toolCall("c2", "read", nil), toolCall("c3", "write", nil)),
		modelstest.Reply("never asked"))
	clk := newFake()
	_, chain := testChain(t, clk, engineModel{name: "Alice Model", wire: "alice-wire", client: p})
	f := newEngineFixture(t, chain, clk)
	f.env.exclusive = map[string]bool{"write": true}
	running := make(chan struct{}, 1)
	var writes, reads atomic.Int32
	f.tool("write", func(ctx context.Context, _ map[string]any) *toolkit.Result {
		writes.Add(1)
		running <- struct{}{}
		<-ctx.Done()
		return toolkit.ErrorResult("stopped: " + ctx.Err().Error())
	})
	f.tool("read", func(context.Context, map[string]any) *toolkit.Result {
		reads.Add(1)
		return toolkit.SilentResult("read")
	})
	handles := make(chan *turnHandle, 1)
	f.spec.onHandle = func(h *turnHandle) { handles <- h }
	turn := newEngineTurn(f.spec, []spawnllm.Message{{Role: "user", Content: "hello"}})
	done := startTurn(turn)
	h := waitHandle(t, handles)
	<-running
	h.Interrupt()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the interrupted turn reported no error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the turn did not end")
	}
	if writes.Load() != 1 || reads.Load() != 0 {
		t.Fatalf("ran %d writes and %d reads, want 1 and 0: a queued call ran after the stop", writes.Load(), reads.Load())
	}
	var results []string
	for _, m := range f.cm.stored {
		if m.Role == "tool" {
			results = append(results, m.ToolCallID+"="+m.Content)
		}
	}
	want := []string{"c1=stopped: context canceled", "c2=" + hook.InterruptedText, "c3=" + hook.InterruptedText}
	if !slices.Equal(results, want) {
		t.Fatalf("stored results = %v, want %v", results, want)
	}
	var interrupted []string
	for _, ev := range f.rec.all() {
		if fin, ok := ev.(hook.ToolCallFinished); ok && fin.Interrupted {
			interrupted = append(interrupted, fin.Call.ID)
		}
	}
	if !slices.Equal(interrupted, []string{"c2", "c3"}) {
		t.Fatalf("interrupted calls = %v, want [c2 c3]", interrupted)
	}
	if n := countKind(f.rec, "ToolCallFinished"); n != 3 {
		t.Fatalf("ToolCallFinished %d times, want 3", n)
	}
}
