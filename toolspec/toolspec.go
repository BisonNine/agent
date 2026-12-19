/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package toolspec

import "context"

// Parameter describes one tool input with rich, declarative metadata. It is the
// single source of truth for a parameter; hosts derive their JSON Schema (and any
// SDK-specific tool options) from it via ParametersToSchema or a host adapter.
type Parameter struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Required    bool           `json:"required"`
	Type        string         `json:"type"` // string|number|integer|boolean|array|object
	Items       string         `json:"items,omitempty"`
	Default     any            `json:"default,omitempty"`
	Enum        []any          `json:"enum,omitempty"`
	Pattern     string         `json:"pattern,omitempty"`
	Minimum     *float64       `json:"minimum,omitempty"`
	Maximum     *float64       `json:"maximum,omitempty"`
	MinLength   *int           `json:"minLength,omitempty"`
	MaxLength   *int           `json:"maxLength,omitempty"`
	Format      string         `json:"format,omitempty"`
	Examples    []any          `json:"examples,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

// ToolHints carries the MCP tool annotations. A nil pointer means "unspecified".
type ToolHints struct {
	ReadOnly    *bool
	Destructive *bool
	Idempotent  *bool
	OpenWorld   *bool
}

// Result is the structured return of a tool. It carries model-facing and
// user-facing content, media and status flags so a host loses nothing adopting it;
// hosts that only want text read ForLLM.
type Result struct {
	ForLLM  string   `json:"for_llm"`            // required: model-facing content
	ForUser string   `json:"for_user,omitempty"` // optional: routed to the human by the host
	Silent  bool     `json:"silent,omitempty"`
	IsError bool     `json:"is_error,omitempty"`
	Async   bool     `json:"async,omitempty"`
	Media   []string `json:"media,omitempty"`  // media-store refs (host resolves)
	Images  []string `json:"images,omitempty"` // base64 "data:<mime>;base64,…" URIs for the model to view (host delivers to vision-capable models)
	Err     error    `json:"-"`                // internal detail; not the control-flow signal
	// Documents are files the tool produced (a report, an export), for the
	// host to save or deliver; see Document. ForLLM stays complete without
	// them, so a host that ignores them loses nothing. Not serialised.
	Documents []Document `json:"-"`
}

// Document is one file a tool produced. The tool supplies the content and
// suggests a name; it never chooses where the file goes. The host decides
// that: it may save the document, show its text to the user, send it to the
// user as a file, or ignore it. A host that delivers a document may give
// the model a short note in place of ForLLM.
type Document struct {
	// Name is the suggested file name, with its extension ("report.md"). A
	// hint only: the host makes it safe and may change it.
	Name string
	// MIMEType is the content type ("text/markdown").
	MIMEType string
	// Data is the content.
	Data []byte
}

// What a host does with a tool's document, as DocumentOutput.Deliver and as
// the choice a host offers the model for a call.
const (
	// DeliverReturn gives the tool's output to the model, as for a tool with
	// no document.
	DeliverReturn = "return"
	// DeliverShow shows the document's text to the user.
	DeliverShow = "show"
	// DeliverFile sends the document to the user as a file.
	DeliverFile = "file"
)

// ValidDelivery reports whether s is one of the Deliver values.
func ValidDelivery(s string) bool {
	return s == DeliverReturn || s == DeliverShow || s == DeliverFile
}

// DocumentOutput declares that a tool returns its output as a document
// (Result.Documents) as well as in ForLLM, so a host can offer the model a
// choice of delivery for each call.
type DocumentOutput struct {
	// Deliver is the delivery the tool asks for when the call names none:
	// one of the Deliver values, or "" for the host's default.
	Deliver string
}

// ToolCall bundles everything one invocation needs. It is per-call and never
// retained, so carrying Ctx in the struct follows the net/http.Request precedent
// (the accepted exception to "don't store context in a struct").
type ToolCall struct {
	Ctx     context.Context
	Args    map[string]any
	AgentID string
	Session string // resolved session key ("" if none)
	Channel string
	ChatID  string
	// Notify delivers a late result for async tools. nil ⇒ the host has no async
	// delivery path; an async tool must check for nil and degrade gracefully.
	Notify func(*Result)
}

// ToolHandler runs one invocation. Ctx is on the call; error is returned
// separately (idiomatic — keeps errors.Is/As working). Result.IsError/Err
// describe the user-facing outcome and are distinct from the returned error.
type ToolHandler func(call *ToolCall) (*Result, error)

// ToolDefinition is everything needed to expose one tool. Name is BARE (no
// namespace); the aggregator applies the namespace prefix.
type ToolDefinition struct {
	Name        string
	Description string
	Parameters  []Parameter
	// RawSchema is an optional pre-built JSON Schema (object). When set it is used
	// verbatim instead of deriving the schema from Parameters — a migration aid for
	// tools that already carry a hand-written schema. Prefer Parameters for new tools.
	RawSchema map[string]any
	Hints     *ToolHints
	Handler   ToolHandler

	// SessionScoped declares the tool needs ToolCall.Session populated.
	SessionScoped bool
	// Async declares the tool may use ToolCall.Notify and return Result.Async.
	Async bool

	// PrimaryOnly declares the tool is available only to a primary (top-level)
	// agent, never to a spawned sub-agent. Sub-agent tool registries exclude these
	// regardless of the per-agent allowlist, and execution rejects them as
	// defense-in-depth. Use for capabilities a worker must not have — e.g.
	// agent_spawn (prevents recursion), cron_schedule, and the cognitive-memory
	// WRITE tools (sub-agents get read-only memory).
	PrimaryOnly bool

	// DefaultAllow controls whether the tool is exposed to clients by default
	// (the default per-agent allowlist and the default MCP-host allowlist). It is
	// an optional bool so the safe default is **deny**: a tool that does not set
	// it (nil) — or sets it false — is NOT available to clients unless explicitly
	// allowed. A tool must opt in with a pointer to true to be on by default.
	DefaultAllow *bool

	// Host metadata (a host may use these for GUI grouping + config gating;
	// other hosts may ignore them).
	Category  string
	ConfigKey string

	// Group names the tool set this tool belongs to (e.g. a service or upstream
	// server). Hosts that hide tools behind progressive discovery use it with
	// RevealTogether to reveal a whole set at once. Empty ⇒ ungrouped.
	Group string
	// RevealTogether asks a discovery-aware host to reveal every tool sharing this
	// tool's Group as soon as any one of them is revealed, so a small, cohesive set
	// (e.g. one service's tools) is unlocked in a single search instead of one tool
	// at a time. Hosts without progressive discovery ignore it.
	RevealTogether bool

	// Document declares that the tool returns its output as a document; nil
	// means it does not. See DocumentOutput.
	Document *DocumentOutput

	// Exclusive declares that a call of the tool must not overlap the other
	// calls of the batch a model asked for: it changes what they read, or
	// must see what the earlier ones did. A host that runs a batch in
	// parallel starts it after every earlier call has ended and starts no
	// later call until it has ended. Hosts that run calls one at a time
	// ignore it.
	Exclusive bool
}

// Schema returns the tool's JSON Schema: RawSchema verbatim when set, otherwise
// derived from Parameters.
func (d ToolDefinition) Schema() map[string]any {
	if d.RawSchema != nil {
		return d.RawSchema
	}
	return ParametersToSchema(d.Parameters)
}

// DefaultAllowed reports the effective default-allow decision: true only when
// DefaultAllow is explicitly set to true. nil or false ⇒ denied by default.
func (d ToolDefinition) DefaultAllowed() bool {
	return d.DefaultAllow != nil && *d.DefaultAllow
}

// Allow is a convenience for setting DefaultAllow in a literal: DefaultAllow: toolspec.Allow(true).
func Allow(v bool) *bool { return &v }

// DataStore is an optional key-value persistence capability a host may provide
// to tools that must persist small records across restarts — e.g. OAuth tokens,
// refresh tokens, or per-service credentials. Values are opaque bytes (the tool
// owns their encoding); records are grouped by a collection so a host can
// partition them (a table, bucket, or directory per collection). Expiry, if
// any, is the tool's concern — encode it in the value.
//
// A nil DataStore (Deps.DB == nil) means the host offers no persistence: a tool
// that needs it must degrade gracefully (e.g. support only stateless auth). The
// store a provider receives is host-scoped — e.g. one store per agent — so
// tools use flat keys within a collection and rely on the host for isolation.
type DataStore interface {
	// Get returns the value stored under (collection, key). ok is false when no
	// such record exists; err is reserved for real backend failures.
	Get(ctx context.Context, collection, key string) (value []byte, ok bool, err error)
	// Set writes value under (collection, key), overwriting any prior value.
	Set(ctx context.Context, collection, key string, value []byte) error
	// Delete removes (collection, key). Deleting an absent record is not an error.
	Delete(ctx context.Context, collection, key string) error
}

// Deps is dependency injection handed to a provider at construction time.
// Capabilities a host may not offer are nilable; a provider whose tools need a
// nil capability should omit those tools.
type Deps struct {
	Cfg       any // host's own config type; providers type-assert
	AgentID   string
	Workspace string
	// ConfigDir is a host-provided directory where a provider finds its own
	// config files and any environment/secret files. "" ⇒ unset (the provider
	// falls back to its own default or has no file-based config). A host may pass a
	// per-provider dir (e.g. <data>/<provider>); hosts that don't use it leave it "".
	ConfigDir string
	// DB is an optional persistence capability (see DataStore). nil ⇒ the host
	// offers no persistence; tools that need it must degrade.
	DB DataStore
	// Spawn launches sub-agent workers. When non-nil it holds the host's spawner
	// implementation; recover it with a type assertion to the host's spawner type.
	// nil ⇒ this host cannot launch sub-agents. The host injects one robust spawner
	// here so any tool package (internal or external/MCP) can launch workers by DI.
	Spawn any
	// Host carries host-specific, strongly-typed dependencies (a host may pass
	// its own rich dependency struct here; providers type-assert).
	Host any
}

// ToolProvider is the portable core: a package returns its tools (bare-named).
type ToolProvider interface {
	RegisterTools(deps Deps) []ToolDefinition
}

// HostMeta is optional provider metadata a host may use for config gating and
// GUI grouping. Full-featured hosts use it; minimal hosts can skip it.
type HostMeta interface {
	Namespace() string
	Description() string
	Available(cfg any) (ok bool, reason string)
}

// ParametersToSchema renders []Parameter as a JSON Schema object
// ({type, properties, required}). Hosts that take a raw schema (an MCP host,
// LLM tool definitions) use this; SDK-specific hosts may build options instead.
func ParametersToSchema(params []Parameter) map[string]any {
	properties := make(map[string]any, len(params))
	var required []string
	for _, p := range params {
		prop := map[string]any{}
		if p.Type != "" {
			prop["type"] = p.Type
		} else {
			prop["type"] = "string"
		}
		if p.Description != "" {
			prop["description"] = p.Description
		}
		if len(p.Enum) > 0 {
			prop["enum"] = p.Enum
		}
		if p.Default != nil {
			prop["default"] = p.Default
		}
		if p.Pattern != "" {
			prop["pattern"] = p.Pattern
		}
		if p.Format != "" {
			prop["format"] = p.Format
		}
		if p.Minimum != nil {
			prop["minimum"] = *p.Minimum
		}
		if p.Maximum != nil {
			prop["maximum"] = *p.Maximum
		}
		if p.MinLength != nil {
			prop["minLength"] = *p.MinLength
		}
		if p.MaxLength != nil {
			prop["maxLength"] = *p.MaxLength
		}
		if len(p.Examples) > 0 {
			prop["examples"] = p.Examples
		}
		if p.Type == "array" {
			itemType := p.Items
			if itemType == "" {
				itemType = "string"
			}
			prop["items"] = map[string]any{"type": itemType}
		}
		properties[p.Name] = prop
		if p.Required {
			required = append(required, p.Name)
		}
	}
	schema := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}
