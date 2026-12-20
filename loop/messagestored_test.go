/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package loop

// MessageStored: the turn's message in the session, reported once the
// session accepted it and before anything that can still fail the start of
// the turn.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"go.bison9.com/agent/hook"
)

// storedTap records, in order, the turn's steps around storing its message:
// TurnStarted, BeforeTurn, MessageStored (with what the context manager and
// the session store had done by then), BeforeLoop and LoopStarted.
type storedTap struct {
	mu    sync.Mutex
	steps []string
}

func (s *storedTap) add(step string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = append(s.steps, step)
}

func (s *storedTap) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.steps)
}

// tapStored registers the plugin that fills a storedTap on f's turn.
func tapStored(f *engineFixture) *storedTap {
	tap := &storedTap{}
	f.spec.hooks.add(hook.Plugin{
		Name: "tap",
		BeforeTurn: func(context.Context, *hook.Turn) (*hook.TurnResult, error) {
			tap.add("BeforeTurn")
			return nil, nil //nolint:nilnil // (nil, nil): the turn goes on
		},
		BeforeLoop: func(context.Context, *hook.Loop) error {
			tap.add("BeforeLoop")
			return nil
		},
		OnEvent: func(_ context.Context, ev hook.Event) {
			switch e := ev.(type) {
			case hook.TurnStarted:
				tap.add("TurnStarted")
			case hook.MessageStored:
				tap.add(fmt.Sprintf("MessageStored %q cm=%v store=%v", e.Message.Text, f.cm.events(), f.store.events()))
			case hook.LoopStarted:
				tap.add("LoopStarted")
			}
		},
	})
	return tap
}

// countStored is how many MessageStored f's turn emitted.
func countStored(f *engineFixture) int {
	n := 0
	for _, ev := range f.rec.all() {
		if _, ok := ev.(hook.MessageStored); ok {
			n++
		}
	}
	return n
}

func TestEngine_MessageStored(t *testing.T) {
	t.Run("after the store, before assembly", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			reset bool
			cm    string // the context manager's log at MessageStored
		}{
			{"ordinary", false, "[add:user]"},
			{"reset", true, "[reset add:user]"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := beforeLoopFixture(t)
				f.spec.options.AlreadyStored = false
				f.spec.options.ResetSession = tc.reset
				f.spec.message = hook.Message{Text: "hello", Media: []string{"media://1"}, Kind: "callback"}
				tap := tapStored(f)
				f.spec.hooks.add(hook.Plugin{Name: "edit", BeforeTurn: func(_ context.Context, turn *hook.Turn) (*hook.TurnResult, error) {
					turn.Message.Text = "[note] hello"
					return nil, nil //nolint:nilnil // (nil, nil): the turn goes on
				}})
				if _, _, err := f.run(t); err != nil {
					t.Fatal(err)
				}
				want := []string{
					"TurnStarted", "BeforeTurn",
					`MessageStored "[note] hello" cm=` + tc.cm + ` store=[]`,
					"BeforeLoop", "LoopStarted",
				}
				if got := tap.all(); !slices.Equal(got, want) {
					t.Fatalf("steps = %q\nwant    %q", got, want)
				}
				if n := countStored(f); n != 1 {
					t.Fatalf("MessageStored %d times", n)
				}
				for _, ev := range f.rec.all() {
					if e, ok := ev.(hook.MessageStored); ok {
						if e.Message.Kind != "callback" || !slices.Equal(e.Message.Media, []string{"media://1"}) || e.Scope.TurnID != "t1" {
							t.Fatalf("MessageStored = %+v", e)
						}
					}
				}
			})
		}
	})

	t.Run("not when the store refuses the message", func(t *testing.T) {
		f := beforeLoopFixture(t)
		f.spec.options.AlreadyStored = false
		f.cm.failAdd = errors.New("disk full")
		_, _, err := f.run(t)
		if !errors.Is(err, hook.ErrSessionStore) {
			t.Fatalf("error = %v, want a session store error", err)
		}
		if n := countStored(f); n != 0 {
			t.Fatalf("MessageStored %d times for a message the store refused", n)
		}
	})

	t.Run("still when assembly then fails", func(t *testing.T) {
		f := beforeLoopFixture(t)
		f.spec.options.AlreadyStored = false
		boom := errors.New("assembly failed")
		f.cm.failAssemble = boom
		tap := tapStored(f)
		if _, _, err := f.run(t); !errors.Is(err, boom) {
			t.Fatalf("error = %v, want the assembly's", err)
		}
		want := []string{"TurnStarted", "BeforeTurn", `MessageStored "hello" cm=[add:user] store=[]`}
		if got := tap.all(); !slices.Equal(got, want) {
			t.Fatalf("steps = %q\nwant    %q", got, want)
		}
	})

	t.Run("not for a run given AlreadyStored", func(t *testing.T) {
		f := beforeLoopFixture(t)
		tap := tapStored(f)
		if _, _, err := f.run(t); err != nil {
			t.Fatal(err)
		}
		if n := countStored(f); n != 0 {
			t.Fatalf("MessageStored %d times for a message the host stored", n)
		}
		want := []string{"TurnStarted", "BeforeTurn", "BeforeLoop", "LoopStarted"}
		if got := tap.all(); !slices.Equal(got, want) {
			t.Fatalf("steps = %q, want %q", got, want)
		}
	})

	t.Run("not for a turn BeforeTurn answered", func(t *testing.T) {
		f := beforeLoopFixture(t)
		f.spec.options.AlreadyStored = false
		f.spec.hooks.add(hook.Plugin{Name: "person", BeforeTurn: func(context.Context, *hook.Turn) (*hook.TurnResult, error) {
			return &hook.TurnResult{Outcome: hook.OutcomeOK, Reply: "hi"}, nil
		}})
		if _, _, err := f.run(t); err != nil {
			t.Fatal(err)
		}
		if n := countStored(f); n != 0 {
			t.Fatalf("MessageStored %d times for a turn BeforeTurn answered", n)
		}
	})

	t.Run("a consumer's panic is skipped", func(t *testing.T) {
		f := beforeLoopFixture(t)
		f.spec.options.AlreadyStored = false
		f.spec.hooks.add(hook.Plugin{Name: "ack", OnEvent: func(_ context.Context, ev hook.Event) {
			if _, ok := ev.(hook.MessageStored); ok {
				panic("Bob's bug")
			}
		}})
		_, res, err := f.run(t)
		if err != nil || res.content != "done" {
			t.Fatalf("turn = %+v, %v; want it answered", res, err)
		}
	})
}
