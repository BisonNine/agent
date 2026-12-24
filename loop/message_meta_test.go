/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package loop

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"go.bison9.com/agent/ctxengine"
	"go.bison9.com/agent/hook"
	"go.bison9.com/agent/models/modelstest"
	"go.bison9.com/agent/spawnllm"
	"go.bison9.com/agent/toolkit"
)

// metaContext is a fakeContext that keeps metadata: the meta each message
// was stored with, by seq.
type metaContext struct {
	*fakeContext

	mu   sync.Mutex
	meta map[int64]map[string]string
}

var _ ctxengine.MessageMetaAdder = (*metaContext)(nil)

func (m *metaContext) with(seq int64, err error, meta map[string]string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.meta == nil {
		m.meta = map[int64]map[string]string{}
	}
	m.meta[seq] = meta
	return seq, err
}

func (m *metaContext) AddUserMessageWithMeta(ctx context.Context, msg spawnllm.Message, meta map[string]string) (int64, error) {
	seq, err := m.AddUserMessage(ctx, msg)
	return m.with(seq, err, meta)
}

func (m *metaContext) AddAssistantMessageWithMeta(ctx context.Context, msg spawnllm.Message, meta map[string]string) (int64, error) {
	seq, err := m.AddAssistantMessage(ctx, msg)
	return m.with(seq, err, meta)
}

func (m *metaContext) AddToolCallMessageWithMeta(ctx context.Context, msg spawnllm.Message, meta map[string]string) (int64, error) {
	seq, err := m.AddToolCallMessage(ctx, msg)
	return m.with(seq, err, meta)
}

// newMetaFixture is a turn that stores its message ("hello", with
// userMeta), calls a tool with some text, then replies, under replyMeta.
func newMetaFixture(t *testing.T, userMeta, replyMeta map[string]string) *spanFixture {
	t.Helper()
	call := callStep(toolCall("c1", "noop", nil))
	call.Response.Content = "Looking."
	f := newSpanFixture(t, call, modelstest.Reply("done"))
	f.tool("noop", func(context.Context, map[string]any) *toolkit.Result { return toolkit.SilentResult("ok") })
	f.spec.message = hook.Message{Text: "hello", Meta: userMeta}
	f.spec.options = hook.RunOptions{ReplyMeta: replyMeta}
	return f
}

// The turn's message is stored with its Meta, each assistant message (the
// one carrying the tool calls and the reply) with ReplyMeta, the tool result
// with none; MessageStored reports the message with a copy of its Meta.
func TestEngine_MessageMeta(t *testing.T) {
	userMeta := map[string]string{"run": "r1", "sender": "Alice"}
	replyMeta := map[string]string{"run": "r1"}
	f := newMetaFixture(t, userMeta, replyMeta)
	mc := &metaContext{fakeContext: f.cm}
	f.spec.cm = mc
	if _, _, err := f.run(t); err != nil {
		t.Fatal(err)
	}

	if got := storedRoles(f.cm); !reflect.DeepEqual(got, []string{"user", "assistant", "tool", "assistant"}) {
		t.Fatalf("stored = %v", got)
	}
	want := map[int64]map[string]string{1: userMeta, 2: replyMeta, 4: replyMeta}
	if !reflect.DeepEqual(mc.meta, want) {
		t.Errorf("meta by seq = %v, want %v", mc.meta, want)
	}
	for _, ev := range f.rec.all() {
		if ms, ok := ev.(hook.MessageStored); ok && !reflect.DeepEqual(ms.Message.Meta, userMeta) {
			t.Errorf("MessageStored meta = %v", ms.Message.Meta)
		}
	}
}

// Without metadata, or on a context manager that cannot keep it, every
// message is stored by the plain Add methods.
func TestEngine_MessageMetaOff(t *testing.T) {
	t.Run("no meta", func(t *testing.T) {
		f := newMetaFixture(t, nil, nil)
		mc := &metaContext{fakeContext: f.cm}
		f.spec.cm = mc
		if _, _, err := f.run(t); err != nil {
			t.Fatal(err)
		}
		if mc.meta != nil || len(f.cm.stored) != 4 {
			t.Errorf("meta = %v, stored %d", mc.meta, len(f.cm.stored))
		}
	})
	t.Run("manager without meta", func(t *testing.T) {
		f := newMetaFixture(t, map[string]string{"run": "r1"}, map[string]string{"run": "r1"})
		if _, _, err := f.run(t); err != nil {
			t.Fatal(err)
		}
		if got := storedRoles(f.cm); !reflect.DeepEqual(got, []string{"user", "assistant", "tool", "assistant"}) {
			t.Errorf("stored = %v", got)
		}
	})
}

// A retried turn (AlreadyStored) stores only its reply, with ReplyMeta.
func TestEngine_MessageMetaAlreadyStored(t *testing.T) {
	f := newSpanFixture(t, modelstest.Reply("done"))
	f.spec.message = hook.Message{Text: "hello", Meta: map[string]string{"run": "r1"}}
	f.spec.options = hook.RunOptions{AlreadyStored: true, ReplyMeta: map[string]string{"run": "r2"}}
	mc := &metaContext{fakeContext: f.cm}
	f.spec.cm = mc
	if _, _, err := f.run(t); err != nil {
		t.Fatal(err)
	}
	if want := map[int64]map[string]string{1: {"run": "r2"}}; !reflect.DeepEqual(mc.meta, want) {
		t.Errorf("meta by seq = %v, want %v", mc.meta, want)
	}
}
