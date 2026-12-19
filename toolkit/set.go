/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package toolkit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// Registry is what an agent reads its tools from: a snapshot per model
// call, execution, and change notices. A *Catalog (through its default set)
// and a *Set both satisfy it.
type Registry interface {
	// Snapshot returns the tools offered now. Take one per model call.
	Snapshot() *Snapshot
	// Execute runs a tool by internal or external name against the current
	// contents (see Set.Execute).
	Execute(ctx context.Context, name string, args map[string]any, cb AsyncCallback) *Result
	// Version changes whenever what is offered may have changed.
	Version() uint64
	// Subscribe registers fn for change notices (see Set.Subscribe).
	Subscribe(fn func(Change)) (unsubscribe func())
}

// AllowChecker decides which of a catalogue's tools a set is granted, by
// internal name. It is the host's grant policy; the toolkit only asks it.
type AllowChecker interface {
	IsToolAllowed(name string) bool
}

// Errors carried in a refused or failed call's Result.Err, and returned by
// ExecuteUnattended.
var (
	// ErrToolNotFound: no tool of that name is registered.
	ErrToolNotFound = errors.New("tool not found")
	// ErrToolRemoved: the tool was in the snapshot the call came from and
	// has been removed since.
	ErrToolRemoved = errors.New("tool no longer available")
	// ErrToolDisabled: the tool is registered but switched off.
	ErrToolDisabled = errors.New("tool is disabled")
	// ErrToolNotRegistered is ExecuteUnattended's refusal of a tool the set
	// does not hold.
	ErrToolNotRegistered = errors.New("tool not registered")
	// ErrToolSessionScoped is ExecuteUnattended's refusal of a
	// SessionScoped tool.
	ErrToolSessionScoped = errors.New("tool is session-scoped")
)

// setConfig is one immutable version of a set's own settings.
type setConfig struct {
	version  uint64
	allow    AllowChecker    // nil grants every tool
	disabled map[string]bool // names switched off for this set (see catState.disabled)
}

// denyAll is the grant of a named set nobody has granted anything.
type denyAll struct{}

func (denyAll) IsToolAllowed(string) bool { return false }

// Set is the tools one agent is granted from a catalogue, each listed or
// hidden. It holds no tools of its own: it is a view onto its catalogue, so
// every change to the catalogue reaches it at the next snapshot. It is safe
// for concurrent use. Obtain one from a Catalog; the zero value is not
// usable.
type Set struct {
	cat *Catalog
	key uint64 // its settings in the catalogue state

	subMu  sync.Mutex
	subs   map[uint64]func(Change)
	nextID uint64

	statMu   sync.Mutex
	stats    map[string]*statEntry // internal name → its count
	statSeen uint64                // the catalogue version stats were last pruned at
}

// statEntry is one tool's count and the incarnation of its name it counts.
type statEntry struct {
	stat Stat
	born uint64 // catState.born of the name when counting began
}

func newSet(c *Catalog, key uint64) *Set {
	return &Set{cat: c, key: key, subs: map[uint64]func(Change){}, stats: map[string]*statEntry{}}
}

// load returns the current generation and the set's settings in it: one
// atomic load, so the two always belong together.
func (s *Set) load() (*catState, *setConfig) {
	st := s.cat.state.Load()
	return st, st.cfg(s.key)
}

// granted reports whether cfg grants name.
func (cfg *setConfig) granted(name string) bool {
	return cfg.allow == nil || cfg.allow.IsToolAllowed(name)
}

// enabled reports whether name is on at both levels.
func enabled(st *catState, cfg *setConfig, name string) bool {
	return !st.disabled[name] && !cfg.disabled[name]
}

// offered returns the tools the set offers under st and cfg: granted and
// enabled ones.
func (s *Set) offered(st *catState, cfg *setConfig) map[string]*entry {
	out := make(map[string]*entry, len(st.entries))
	for name, e := range st.entries {
		if enabled(st, cfg, name) && cfg.granted(name) {
			out[name] = e
		}
	}
	return out
}

// Version changes whenever what the set offers may have changed: a change
// to the catalogue or to the set's own settings. It never goes back,
// including across Adopt.
func (s *Set) Version() uint64 {
	st, cfg := s.load()
	return st.version + cfg.version
}

// Snapshot returns the tools the set offers now: granted, listed and
// hidden. Take one per model call; a turn sees later changes at its next
// snapshot.
func (s *Set) Snapshot() *Snapshot {
	st, cfg := s.load()
	return newSnapshot(s, st, cfg)
}

// Subscribe registers fn to be called once for every change to the tools
// the set offers, with what changed. A change that alters nothing the set
// offers sends nothing.
//
// Notices are delivered in commit order, one at a time, on a delivery
// goroutine of the catalogue's, never on the writer's: a writer returns
// before its notice is delivered. A caller that must wait for a notice
// waits in fn (for instance on a channel fn sends to). fn may call the
// registry, including to change it; that change is delivered after fn
// returns. fn should not block for long: it holds up every later notice,
// though not any writer. A panic in fn is logged and does not stop
// delivery to other subscribers or of later notices.
//
// fn may run once more after unsubscribe returns, when that notice was
// already being delivered on another goroutine. A nil fn registers nothing
// and unsubscribe does nothing.
func (s *Set) Subscribe(fn func(Change)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	c := s.cat
	c.mu.Lock()
	s.subMu.Lock()
	s.nextID++
	id := s.nextID
	s.subs[id] = fn
	s.subMu.Unlock()
	c.watched[s]++
	c.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			s.subMu.Lock()
			delete(s.subs, id)
			s.subMu.Unlock()
			if c.watched[s]--; c.watched[s] <= 0 {
				delete(c.watched, s)
			}
			c.mu.Unlock()
		})
	}
}

// subscribed reports whether subscriber id is still registered.
func (s *Set) subscribed(id uint64) bool {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	_, ok := s.subs[id]
	return ok
}

// subscribers returns the current subscribers in registration order.
// Caller holds the catalogue's write lock.
func (s *Set) subscribers() []subscriber {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	out := make([]subscriber, 0, len(s.subs))
	for _, id := range slices.Sorted(maps.Keys(s.subs)) {
		out = append(out, subscriber{id: id, fn: s.subs[id]})
	}
	return out
}

// info describes e as seen by the set under st and cfg.
func (s *Set) info(st *catState, cfg *setConfig, e *entry) Info {
	return Info{
		Name:           e.name,
		Published:      st.offered[e.name],
		Tool:           e.tool,
		Hidden:         e.hidden,
		Group:          e.group,
		RevealTogether: e.reveal,
		Meta:           e.meta,
		Source:         e.source,
		Enabled:        enabled(st, cfg, e.name),
	}
}

// List returns every tool granted to the set, enabled or not, sorted by
// internal name.
func (s *Set) List() []Info {
	st, cfg := s.load()
	out := make([]Info, 0, len(st.names))
	for _, name := range st.names {
		if cfg.granted(name) {
			out = append(out, s.info(st, cfg, st.entries[name]))
		}
	}
	return out
}

// Listed returns the listed tools the set offers now (Snapshot().Listed()).
func (s *Set) Listed() []Info { return s.Snapshot().Listed() }

// Hidden returns the hidden tools the set offers now (Snapshot().Hidden()).
func (s *Set) Hidden() []Info { return s.Snapshot().Hidden() }

// Get returns the granted tool registered under exactly name, enabled or
// not.
func (s *Set) Get(name string) (Info, bool) {
	st, cfg := s.load()
	return s.get(st, cfg, name)
}

func (s *Set) get(st *catState, cfg *setConfig, name string) (Info, bool) {
	e, ok := st.entries[name]
	if !ok || !cfg.granted(name) {
		return Info{}, false
	}
	return s.info(st, cfg, e), true
}

// Lookup is Get that also finds a tool by its ExternalName; Info.Name is
// the internal name.
func (s *Set) Lookup(name string) (Info, bool) {
	st, cfg := s.load()
	e, canonical := st.lookup(name)
	if e == nil || !cfg.granted(canonical) {
		return Info{}, false
	}
	return s.info(st, cfg, e), true
}

// Stat counts the calls of one tool that ran through a set.
type Stat struct {
	Name   string
	Calls  uint64
	Errors uint64 // calls whose result was an error
}

// Stats returns a count per tool of the calls that ran through the set,
// sorted by name. Calls the set refused (an unknown, ungranted, disabled or
// removed tool) are not counted. A tool's count is dropped when it is
// removed from the catalogue; one replaced under the same name keeps it.
func (s *Set) Stats() []Stat {
	s.statMu.Lock()
	defer s.statMu.Unlock()
	s.pruneStatsLocked(s.cat.state.Load())
	out := make([]Stat, 0, len(s.stats))
	for _, name := range slices.Sorted(maps.Keys(s.stats)) {
		out = append(out, s.stats[name].stat)
	}
	return out
}

// count records one call of name. A name the catalogue no longer holds is
// not counted, so a call finishing after its tool was removed leaves no
// count behind.
func (s *Set) count(name string, r *Result) {
	s.statMu.Lock()
	defer s.statMu.Unlock()
	st := s.cat.state.Load()
	born, ok := st.born[name]
	if !ok {
		return
	}
	s.pruneStatsLocked(st)
	e := s.stats[name]
	if e == nil || e.born != born {
		e = &statEntry{stat: Stat{Name: name}, born: born}
		s.stats[name] = e
	}
	e.stat.Calls++
	if r.IsError {
		e.stat.Errors++
	}
}

// pruneStatsLocked drops the counts of names st no longer holds, or holds
// as a later incarnation. It does the work once per catalogue version.
// Caller holds statMu.
func (s *Set) pruneStatsLocked(st *catState) {
	if st.version == s.statSeen {
		return
	}
	s.statSeen = st.version
	for name, e := range s.stats {
		if born, ok := st.born[name]; !ok || born != e.born {
			delete(s.stats, name)
		}
	}
}

// Execute runs a tool, by internal name or ExternalName, against the
// current contents: a tool removed or disabled a moment ago is not run,
// and one added a moment ago is. When cb is non-nil and the tool is an
// AsyncExecutor, ExecuteAsync is called. Refusals and failures are
// ordinary error results, never a panic:
//
//   - no such tool: `tool "x" not found` (ErrToolNotFound)
//   - not granted to the set: NotEnabledMessage, an expected refusal
//   - disabled in the catalogue or the set: `tool "x" is disabled`, an
//     expected refusal (ErrToolDisabled)
//   - arguments that do not fit the tool's schema (CheckArguments): what
//     is wrong and what the tool takes (ErrInvalidArguments)
//
// The caller sets who the call is for on ctx (WithChat, WithSessionKey,
// WithAgentID). Arguments are never logged.
func (s *Set) Execute(ctx context.Context, name string, args map[string]any, cb AsyncCallback) *Result {
	return s.ExecuteGated(ctx, name, args, cb, nil)
}

// Gate decides, for the tool a call resolved to, whether it may run.
// Returning a non-nil Result refuses the call: that Result is returned and
// the tool is not run. It is called at most once per call, with the Info of
// the exact tool that would run, from the same generation.
type Gate func(ctx context.Context, info Info) *Result

// ExecuteGated is Execute with a check between resolving the tool and
// running it. name is resolved as Execute resolves it, in one generation;
// a tool not found, removed, not granted or disabled is refused as Execute
// refuses it and gate is not called. Otherwise gate is called with that
// tool's Info; a non-nil result is returned without running the tool (it
// is not counted in Stats, and nothing is logged about it: the gate's
// caller logs its own decisions; the "Tool execution started" record,
// logged on entry to every call, is the only record), and nil runs exactly
// the tool gate saw, never a tool resolved again. A nil gate makes it
// Execute.
func (s *Set) ExecuteGated(ctx context.Context, name string, args map[string]any, cb AsyncCallback, gate Gate) *Result {
	st, cfg := s.load()
	res, _ := s.execute(ctx, st, cfg, name, args, cb, nil, gate)
	return res
}

// execute runs name against one generation (st, cfg), asking gate first
// when it is non-nil. noResult reports a tool that returned nil.
func (s *Set) execute(ctx context.Context, st *catState, cfg *setConfig, name string, args map[string]any,
	cb AsyncCallback, snap *Snapshot, gate Gate,
) (res *Result, noResult bool) {
	log := s.cat.logger
	// Logged on entry, before any refusal, as the call's first record.
	log.InfoContext(ctx, "Tool execution started", "tool", name)
	e, canonical := st.lookup(name)
	if e == nil {
		if snap != nil && snap.has(name) {
			log.WarnContext(ctx, "Tool removed since the model saw it", "tool", name)
			return ErrorResult(fmt.Sprintf("tool %q is no longer available", name)).WithError(ErrToolRemoved), false
		}
		log.ErrorContext(ctx, "Tool not found", "tool", name)
		return ErrorResult(fmt.Sprintf("tool %q not found", name)).WithError(ErrToolNotFound), false
	}
	if !cfg.granted(canonical) {
		log.WarnContext(ctx, "Tool execution denied by agent allowlist", "tool", canonical)
		return ErrorResult(NotEnabledMessage(name)).WithError(Refusal(fmt.Errorf("tool not permitted: %s", name))), false
	}
	if !enabled(st, cfg, canonical) {
		log.WarnContext(ctx, "Tool is disabled", "tool", canonical)
		return ErrorResult(fmt.Sprintf("tool %q is disabled", name)).WithError(Refusal(ErrToolDisabled)), false
	}
	// Checked before the gate, so a call that cannot be meant is never put
	// to a person for approval. Only the names of the arguments are logged.
	if problems := CheckArguments(e.tool.Parameters(), args); len(problems) > 0 {
		summary := strings.Join(problems, "; ")
		if _, undecoded := args[rawArgument]; undecoded && len(args) == 1 {
			summary = "the arguments were not a valid JSON object"
		}
		log.WarnContext(ctx, "Tool call refused: invalid arguments", "tool", name, "problems", summary)
		return ErrorResult(invalidArgumentsText(name, e.tool.Parameters(), problems)).WithError(ErrInvalidArguments), false
	}
	if gate != nil {
		// The gate's result is the caller's decision, and the caller's to
		// log: nothing is logged for it here (only the started line above).
		if refused := gate(ctx, s.info(st, cfg, e)); refused != nil {
			return refused, false
		}
	}

	var result *Result
	start := time.Now()
	if async, ok := e.tool.(AsyncExecutor); ok && cb != nil {
		log.DebugContext(ctx, "Executing async tool via ExecuteAsync", "tool", name)
		result = async.ExecuteAsync(ctx, args, cb)
	} else {
		result = e.tool.Execute(ctx, args)
	}
	duration := time.Since(start)
	if result == nil {
		noResult = true
		result = ErrorResult("tool returned no result")
	}
	s.count(canonical, result)

	switch {
	case result.IsError && IsExpectedRefusal(result.Err):
		// A configured permission or limit said no: expected, not a fault.
		log.WarnContext(ctx, "Tool call refused",
			"tool", name, "duration", duration.Milliseconds(), "error", s.cat.truncate(result.ForLLM, logErrorRunes))
	case result.IsError:
		log.ErrorContext(ctx, "Tool execution failed",
			"tool", name, "duration", duration.Milliseconds(), "error", s.cat.truncate(result.ForLLM, logErrorRunes))
	case result.Async:
		log.InfoContext(ctx, "Tool started (async)", "tool", name, "duration", duration.Milliseconds())
	default:
		log.InfoContext(ctx, "Tool execution completed",
			"tool", name, "duration_ms", duration.Milliseconds(), "result_length", len(result.ForLLM))
	}
	return result, noResult
}

// ExecuteUnattended runs a tool with no session behind it (a scheduled
// probe, a classifier run). It refuses a tool the set does not hold under
// exactly name (ErrToolNotRegistered) and a SessionScoped one
// (ErrToolSessionScoped), passes no async callback, and turns an error
// result into an error carrying the tool's ForLLM text. A tool that
// returns nil fails with `tool "x" returned no result`. The check and the
// call use the same generation.
func (s *Set) ExecuteUnattended(ctx context.Context, name string, args map[string]any) (string, error) {
	return s.ExecuteUnattendedGated(ctx, name, args, nil)
}

// ExecuteUnattendedGated is ExecuteUnattended with gate asked, for the
// exact tool that would run, whether it may (see ExecuteGated). gate is not
// called for a tool ExecuteUnattended refuses. A refusal from gate is
// returned as ExecuteUnattended returns an error result: an error carrying
// its ForLLM text, or that text when the result is not an error.
func (s *Set) ExecuteUnattendedGated(ctx context.Context, name string, args map[string]any, gate Gate) (string, error) {
	st, cfg := s.load()
	info, ok := s.get(st, cfg, name)
	if !ok {
		return "", fmt.Errorf("tool %q: %w", name, ErrToolNotRegistered)
	}
	if scoped, isScoped := info.Tool.(SessionScoped); isScoped && scoped.IsSessionScoped() {
		return "", fmt.Errorf("tool %q: %w", name, ErrToolSessionScoped)
	}
	res, noResult := s.execute(ctx, st, cfg, name, args, nil, nil, gate)
	if noResult {
		return "", fmt.Errorf("tool %q returned no result", name)
	}
	if res.IsError {
		return "", fmt.Errorf("tool %q failed: %s", name, res.ForLLM)
	}
	return res.ForLLM, nil
}
