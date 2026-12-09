/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package spawnllm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// killSlack is the tolerance added to the timeout+WaitDelay bound. The bound
// is a hard property of the helper, so the slack only covers scheduler noise.
const killSlack = 2 * time.Second

func TestCappedBuffer(t *testing.T) {
	tests := []struct {
		name         string
		limit        int
		writes       []string
		wantRetained string
		wantReceived int64
		wantExceeded bool
	}{
		{
			name:         "under limit",
			limit:        10,
			writes:       []string{"abc", "de"},
			wantRetained: "abcde",
			wantReceived: 5,
		},
		{
			name:         "exactly limit",
			limit:        5,
			writes:       []string{"abc", "de"},
			wantRetained: "abcde",
			wantReceived: 5,
		},
		{
			name:         "single write past limit keeps prefix",
			limit:        4,
			writes:       []string{"abcdefgh"},
			wantRetained: "abcd",
			wantReceived: 8,
			wantExceeded: true,
		},
		{
			name:         "later writes drained but discarded",
			limit:        4,
			writes:       []string{"abc", "def", "ghi"},
			wantRetained: "abcd",
			wantReceived: 9,
			wantExceeded: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := newCappedBuffer(tc.limit)
			for _, w := range tc.writes {
				n, err := b.Write([]byte(w))
				if err != nil {
					t.Fatalf("Write returned error: %v", err)
				}
				if n != len(w) {
					t.Fatalf("Write returned n=%d, want %d (must report full drain)", n, len(w))
				}
			}
			if got := b.String(); got != tc.wantRetained {
				t.Errorf("String() = %q, want %q", got, tc.wantRetained)
			}
			if got := b.Len(); got != len(tc.wantRetained) {
				t.Errorf("Len() = %d, want %d", got, len(tc.wantRetained))
			}
			if got := b.Received(); got != tc.wantReceived {
				t.Errorf("Received() = %d, want %d", got, tc.wantReceived)
			}
			if got := b.Exceeded(); got != tc.wantExceeded {
				t.Errorf("Exceeded() = %v, want %v", got, tc.wantExceeded)
			}
		})
	}
}

// readPID reads a pid written by a fake CLI's child, waiting briefly for the
// file to appear because the child writes it asynchronously with the
// provider call.
func readPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, err := os.ReadFile(path)
		if err == nil && strings.TrimSpace(string(b)) != "" {
			pid, convErr := strconv.Atoi(strings.TrimSpace(string(b)))
			if convErr != nil {
				t.Fatalf("pid file %q: %v", string(b), convErr)
			}
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid file %s never written", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// runTimeoutWithGrandchild runs a fake CLI, under a claude provider with the
// given timeout, that spawns a grandchild holding stdout and then blocks. It
// checks the call timed out and returns how long it took and the
// grandchild's pid.
func runTimeoutWithGrandchild(t *testing.T, timeout time.Duration, ignoreTerm bool) (time.Duration, int) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	cli := newFakeCLI(t, fakeCLISpec{
		Child: &fakeChild{PIDFile: pidFile, IgnoreTerm: ignoreTerm},
		Block: true,
	})
	p := NewClaudeCliProviderWithTimeout(cli.command, t.TempDir(), timeout, nil, cli.env)

	started := time.Now()
	resp, err := p.Chat(context.Background(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "", nil)
	elapsed := time.Since(started)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
	if resp == nil || resp.Status == nil || resp.Status.StopReason != "timeout" {
		t.Fatalf("resp.Status = %+v, want StopReason timeout", resp)
	}
	return elapsed, readPID(t, pidFile)
}

// TestCLI_TimeoutKillsProcessGroup runs a fake CLI that spawns a grandchild
// holding stdout and then blocks. On timeout the provider must return soon
// after the deadline, well within WaitDelay, and the grandchild must be gone.
// (A grandchild that ignores SIGTERM is a Unix case; see
// TestCLI_TimeoutKillsGrandchildIgnoringSIGTERM.)
func TestCLI_TimeoutKillsProcessGroup(t *testing.T) {
	// Long enough for the fake CLI and its child, two starts of the test
	// binary, to be running before the deadline, even on a slow Windows host.
	const timeout = 3 * time.Second
	elapsed, grandchild := runTimeoutWithGrandchild(t, timeout, false)

	if minElapsed, maxElapsed := timeout, timeout+cliWaitDelay/2; elapsed < minElapsed || elapsed > maxElapsed {
		killGrandchild(t, grandchild)
		t.Fatalf("Chat returned after %s, want within [%s, %s]", elapsed, minElapsed, maxElapsed)
	}
	if !processGone(grandchild, 3*time.Second) {
		killGrandchild(t, grandchild)
		t.Fatalf("grandchild %d survived the timeout", grandchild)
	}
}

// TestCLI_ExitWithPipesHeldOpen covers a CLI that exits successfully but leaves
// a descendant holding stdout: the answer must still be returned once WaitDelay
// releases Wait, and the descendant must be killed.
func TestCLI_ExitWithPipesHeldOpen(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	cli := newFakeCLI(t, fakeCLISpec{
		Child:  &fakeChild{PIDFile: pidFile},
		Stdout: `{"type":"result","result":"done","session_id":"t"}` + "\n",
	})

	p := NewClaudeCliProviderWithTimeout(cli.command, t.TempDir(), time.Minute, nil, cli.env)

	started := time.Now()
	resp, err := p.Chat(context.Background(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "", nil)
	elapsed := time.Since(started)

	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Content != "done" {
		t.Fatalf("Content = %q, want done", resp.Content)
	}
	if elapsed > cliWaitDelay+killSlack {
		t.Fatalf("Chat returned after %s, want within WaitDelay %s", elapsed, cliWaitDelay+killSlack)
	}

	grandchild := readPID(t, pidFile)
	if !processGone(grandchild, 3*time.Second) {
		killGrandchild(t, grandchild)
		t.Fatalf("grandchild %d survived after the CLI exited", grandchild)
	}
}

// TestCLI_StdoutCapExceeded runs a fake CLI that writes past the stdout cap.
// The provider must drain the pipe, return an error naming the cap, and record
// the true byte count.
func TestCLI_StdoutCapExceeded(t *testing.T) {
	overflow := cliStdoutCapBytes + 4096
	cli := newFakeCLI(t, fakeCLISpec{StdoutZeros: overflow})

	p := NewClaudeCliProviderWithTimeout(cli.command, t.TempDir(), time.Minute, nil, cli.env)

	resp, err := p.Chat(context.Background(), testID, []Message{{Role: "user", Content: "hi"}}, nil, "", nil)
	if !errors.Is(err, errCLIOutputCapExceeded) {
		t.Fatalf("err = %v, want errCLIOutputCapExceeded", err)
	}
	if !strings.Contains(err.Error(), "64 MiB") {
		t.Fatalf("error should name the cap: %q", err.Error())
	}
	if resp == nil || resp.Status == nil {
		t.Fatal("expected a status-bearing error response")
	}
	if resp.Status.StopReason != "output_cap" {
		t.Fatalf("StopReason = %q, want output_cap", resp.Status.StopReason)
	}
	if resp.Status.BytesReceived != int64(overflow) {
		t.Fatalf("BytesReceived = %d, want %d (pipe must be fully drained)", resp.Status.BytesReceived, overflow)
	}
}
