/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package toolkit

import (
	"context"

	"go.bison9.com/agent/toolspec"
)

// Tool is the interface every tool implements.
type Tool interface {
	Name() string
	Description() string
	Parameters() map[string]any
	Execute(ctx context.Context, args map[string]any) *Result
}

// AsyncCallback is how an async tool reports completion. ctx lets the
// callback be cancelled when the agent shuts down; result is the tool's
// final result.
type AsyncCallback func(ctx context.Context, result *Result)

// AsyncExecutor is an optional interface for tools that finish later and
// report through a callback. The callback is a parameter of ExecuteAsync,
// never state on the tool, so concurrent calls cannot overwrite each
// other's callbacks on a shared tool instance.
//
// Example:
//
//	func (t *exampleTool) ExecuteAsync(ctx context.Context, args map[string]any, cb AsyncCallback) *Result {
//	    go func() {
//	        result := t.runWork(ctx, args)
//	        if cb != nil { cb(ctx, result) }
//	    }()
//	    return AsyncResult("Work started, will report back")
//	}
type AsyncExecutor interface {
	Tool
	// ExecuteAsync runs the tool asynchronously. cb is invoked, possibly
	// from another goroutine, when the work completes. The registry calls
	// ExecuteAsync only with a non-nil cb.
	ExecuteAsync(ctx context.Context, args map[string]any, cb AsyncCallback) *Result
}

// SessionScoped is an optional interface for tools that need the session
// key on their context (see WithSessionKey and SessionKey). A dispatcher
// that serves tools to an external client (an MCP host) checks for it and
// injects the session key; a tool that calls SessionKey must implement it.
type SessionScoped interface {
	IsSessionScoped() bool
}

// ExternalNamer is implemented by tools that are offered to models and
// external clients under a different name from their registry name (an
// upstream MCP tool registered as "mcp_<server>_<tool>" and offered as
// "<server>_<tool>"). The registry dispatches a call by either name and
// offers the external one unless it would shadow another tool (see
// Info.Published).
type ExternalNamer interface {
	ExternalName() string
}

// DiscoveryGrouped is implemented by tools that belong to a discovery
// group: the definitions FromSpec wraps report toolspec's Group and
// RevealTogether through it.
type DiscoveryGrouped interface {
	DiscoveryGroup() (group string, revealTogether bool)
}

// Exclusive is implemented by tools whose calls must not overlap the other
// calls of the batch a model asked for: a call that changes what other calls
// read (a file write) or that must see what earlier calls did (a shell
// command run after an edit). A dispatcher that runs a batch in parallel
// starts such a call only once every earlier call of the batch has ended, and
// starts no later call until it has ended, so the batch's exclusive calls
// take effect in the order the model gave them. The definitions FromSpec
// wraps report toolspec's Exclusive through it. A tool without it, or that
// reports false, runs beside the others.
type Exclusive interface {
	IsExclusive() bool
}

// IsExclusive reports whether t asks to run alone in its batch (Exclusive).
func IsExclusive(t Tool) bool {
	x, ok := t.(Exclusive)
	return ok && x.IsExclusive()
}

// DocumentProducer is implemented by tools that can say whether they return
// their output as a document (Result.Documents): the definitions FromSpec
// wraps report toolspec's Document through it. ok is false for a tool that
// returns none.
type DocumentProducer interface {
	DocumentOutput() (out toolspec.DocumentOutput, ok bool)
}

// ToolToSchema returns tool's definition in the OpenAI function form
// ({type: function, function: {name, description, parameters}}), with
// free-form object parameters declared open (see OpenObjectProperties).
func ToolToSchema(tool Tool) map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        tool.Name(),
			"description": tool.Description(),
			"parameters":  OpenObjectProperties(tool.Parameters()),
		},
	}
}
