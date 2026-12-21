//go:build unix

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package shell

import (
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"go.bison9.com/agent/toolspec"
)

// Tests that need sh. The simple runner, used where jobs are not supported,
// always runs sh; on Windows jobs are always supported, so it never runs
// there.

// Section 8: without jobs, shell_exec runs and waits, and background and
// shell_ctrl are refused.
func TestWithoutJobSupport(t *testing.T) {
	h := newHarness(t, nil)
	h.tools.jobs = false
	want(t, h.exec("alice", "echo hi", nil), false, "hi")
	want(t, h.exec("alice", "echo bad; exit 3", nil), true, "bad", "Exit code: 3")
	res := h.exec("alice", "seq 1 20000", nil)
	want(t, res, false, "1\n2\n", "20000", "bytes omitted")
	want(t, h.exec("alice", "echo hi", map[string]any{"background": true}), true, "not supported on this platform")
	want(t, h.ctrl("alice", "list", nil), true, "shell_ctrl is not supported on this platform")
	want(t, h.exec("alice", "exec sleep 5", map[string]any{"timeout_seconds": float64(1)}), true, "Command timed out after 1s and was stopped.")
}

// The simple runner reports a command it could not run.
func TestSimpleRunnerStartFailure(t *testing.T) {
	h := newHarness(t, nil)
	h.tools.jobs = false
	want(t, h.exec("alice", "pwd", map[string]any{"working_dir": filepath.Join(h.ws, "missing")}), true, "failed to run command")
}

// Route is called before the process starts, so even a job that ends at once
// has its route when its notice comes; the route is on the notice and on
// the job's audit events. The race this looks for needs jobs that end within
// moments of starting, and many of them: on Windows each job is a PowerShell
// that takes far longer to start and end than that window, and 200 of them
// at once would exhaust the machine rather than test the race.
func TestRouteBeforeNotice(t *testing.T) {
	const runs = 200
	var mu sync.Mutex
	routed := make(map[int]bool)
	next := 0
	notices := make(chan Notice, runs)
	h := newHarness(t, func(c *Config) {
		c.Jobs.Limits.MaxJobs = runs
		c.Route = func(*toolspec.ToolCall) any {
			mu.Lock()
			defer mu.Unlock()
			next++
			routed[next] = true
			return next
		}
		c.Notice = func(n Notice) {
			mu.Lock()
			route, isInt := n.Route.(int)
			ok := isInt && routed[route]
			mu.Unlock()
			if !ok {
				t.Errorf("notice for %s before its route: %v", n.JobID, n.Route)
			}
			notices <- n
		}
	})
	ids := make(map[string]bool)
	for range runs {
		ids[jobID(t, h.exec("alice", "true", map[string]any{"background": true}))] = true
	}
	seen := make(map[any]bool)
	for range runs {
		select {
		case n := <-notices:
			if !ids[n.JobID] || seen[n.Route] {
				t.Fatalf("notice %s route %v: unknown job or route repeated", n.JobID, n.Route)
			}
			seen[n.Route] = true
		case <-time.After(10 * time.Second):
			t.Fatalf("%d notices of %d", len(seen), runs)
		}
	}
	mu.Lock()
	calls := next
	mu.Unlock()
	if calls != runs {
		t.Fatalf("Route called %d times for %d starts", calls, runs)
	}
	for _, e := range h.auditKinds() {
		if e.Route == nil {
			t.Errorf("audit event without its route: %+v", e)
		}
	}
}

// Without jobs the output is wrapped the same way, head and tail apart.
func TestWithoutJobSupportWrapped(t *testing.T) {
	h := newHarness(t, nil)
	h.tools.jobs = false
	res := h.exec("alice", "echo bad; exit 3", nil)
	contents, outside := shellBlocks(t, res.ForLLM)
	if len(contents) != 1 || contents[0] != "bad\n" || outside != "<BLOCK>\nExit code: 3" || res.ForUser != "bad\n\nExit code: 3" {
		t.Fatalf("ForLLM = %q, ForUser = %q", res.ForLLM, res.ForUser)
	}
	res = h.exec("alice", "seq 1 20000", nil)
	contents, outside = shellBlocks(t, res.ForLLM)
	if len(contents) != 2 || !regexp.MustCompile(`^<BLOCK>\n\[\.\.\. \d+ bytes omitted \.\.\.\]\n<BLOCK>$`).MatchString(outside) {
		t.Fatalf("long output: %d blocks, outside %q", len(contents), outside)
	}
}
