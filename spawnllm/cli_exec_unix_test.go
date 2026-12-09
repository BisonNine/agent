//go:build !windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package spawnllm

import (
	"errors"
	"syscall"
	"testing"
	"time"
)

// TestCLI_TimeoutKillsGrandchildIgnoringSIGTERM covers the second step of the
// Unix process-group kill: a grandchild that ignores the SIGTERM sent on
// timeout holds the stdout pipe until WaitDelay closes it, after which only
// the group SIGKILL can remove it.
func TestCLI_TimeoutKillsGrandchildIgnoringSIGTERM(t *testing.T) {
	// Long enough for the fake CLI and its child, two starts of the test
	// binary, to be running before the deadline, even on a slow Windows host.
	const timeout = 3 * time.Second
	elapsed, grandchild := runTimeoutWithGrandchild(t, timeout, true)

	if minElapsed, maxElapsed := timeout+cliWaitDelay, timeout+cliWaitDelay+killSlack; elapsed < minElapsed || elapsed > maxElapsed {
		killGrandchild(t, grandchild)
		t.Fatalf("Chat returned after %s, want within [%s, %s]", elapsed, minElapsed, maxElapsed)
	}
	if !processGone(grandchild, 3*time.Second) {
		killGrandchild(t, grandchild)
		t.Fatalf("grandchild %d survived the timeout", grandchild)
	}
}

// processGone reports whether pid no longer exists, polling for up to wait so
// the kernel has time to reap the orphan after SIGKILL.
func processGone(pid int, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// killGrandchild cleans up a descendant the provider failed to kill, so a
// failing test does not leave it running. It may already have exited.
func killGrandchild(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Errorf("kill grandchild %d: %v", pid, err)
	}
}
