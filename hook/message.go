/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package hook

import "time"

// Message is what a turn answers: the text someone sent and what came with
// it. It is not a provider message; the engine turns it into the user
// message it stores. Host-specific facts about the message (its chat, its
// id, whether a reply is owed) travel on the context passed to Run, in the
// host's own keys.
type Message struct {
	// Text is the message as the model should read it.
	Text string
	// Media are references to attachments (media-store refs, data URLs),
	// in order.
	Media []string
	// Source names the sender, for the stored message; empty for none.
	Source string
	// Kind classifies the message for the session (the stored message's
	// type, such as "callback" for a background result); empty for an
	// ordinary message.
	Kind string
	// Meta is what the host records about the message, stored with it and
	// never sent to a model (memory.StoredMessage.Meta); nil for none.
	Meta map[string]string
}

// UserText is a message of text alone.
func UserText(text string) Message {
	return Message{Text: text}
}

// RunOptions are the settings of one Run. The zero value is an ordinary turn.
type RunOptions struct {
	// AlreadyStored: the message is already in the session (a retry of a
	// turn that failed), so it is not stored again.
	AlreadyStored bool
	// ResetSession: the session's context is reset (its history archived,
	// not deleted) before the message is stored.
	ResetSession bool
	// TurnBudget replaces Limits.TurnBudget for this turn when positive.
	TurnBudget time.Duration
	// Depth is the sub-agent depth the turn runs at (Scope.Depth).
	Depth int
	// TurnID is the turn's id (Scope.TurnID) when the host made one before
	// the run (for its own logs and records); empty means the agent makes
	// one, unless NoTurnID is set.
	TurnID string
	// NoTurnID runs the turn with no id at all: Scope.TurnID stays empty and
	// the engine's lines carry no turn id. It wins over TurnID.
	NoTurnID bool
	// NoEvents: the run's handle keeps none of its events but TurnFinished,
	// so a host that only calls Wait holds no request, response or tool
	// result in memory while the turn runs. Run.Events then yields
	// TurnFinished alone; OnEvent consumers still see every event.
	NoEvents bool
	// ReplyMeta is what the host records about the turn's reply: stored,
	// never sent to a model, with each assistant message the turn stores
	// (its reply, and the messages carrying its tool calls); nil for none.
	ReplyMeta map[string]string
}

// RunOption sets one of the RunOptions.
type RunOption func(*RunOptions)

// AlreadyStored marks a message that is already in the session.
func AlreadyStored() RunOption { return func(o *RunOptions) { o.AlreadyStored = true } }

// ResetSession resets the session's context before the turn.
func ResetSession() RunOption { return func(o *RunOptions) { o.ResetSession = true } }

// TurnBudget gives the turn its own budget, replacing Limits.TurnBudget.
func TurnBudget(d time.Duration) RunOption { return func(o *RunOptions) { o.TurnBudget = d } }

// AtDepth runs the turn at sub-agent depth n.
func AtDepth(n int) RunOption { return func(o *RunOptions) { o.Depth = n } }

// WithTurnID gives the turn the id the host made for it.
func WithTurnID(id string) RunOption { return func(o *RunOptions) { o.TurnID = id } }

// WithoutTurnID runs the turn with no turn id.
func WithoutTurnID() RunOption { return func(o *RunOptions) { o.NoTurnID = true } }

// WithoutEvents runs the turn with a handle that keeps no events but
// TurnFinished: for a host that only calls Wait.
func WithoutEvents() RunOption { return func(o *RunOptions) { o.NoEvents = true } }

// WithReplyMeta records meta with each assistant message the turn stores.
func WithReplyMeta(meta map[string]string) RunOption {
	return func(o *RunOptions) { o.ReplyMeta = meta }
}

// ApplyRunOptions returns the RunOptions opts set, in order. A nil option is
// skipped.
func ApplyRunOptions(opts ...RunOption) RunOptions {
	var o RunOptions
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	return o
}
