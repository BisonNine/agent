//go:build windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package spawnllm

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestCLI_JobReleasedAfterRun checks that runCLI puts the CLI in a job
// object while it runs and closes the job once the run is over, whether the
// CLI finished or was cancelled.
func TestCLI_JobReleasedAfterRun(t *testing.T) {
	t.Run("finished", func(t *testing.T) {
		cli := newFakeCLI(t, fakeCLISpec{Stdout: "ok\n"})
		cmd := newCLICommand(context.Background(), cli.command)
		cmd.Env = applyProviderEnv(nil, cli.env)
		if _, err := runCLI(context.Background(), cmd, discard()); err != nil {
			t.Fatalf("runCLI: %v", err)
		}
		if _, ok := cliJobs.Load(cmd); ok {
			t.Error("the job object is still held after the CLI finished")
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		cli := newFakeCLI(t, fakeCLISpec{Block: true})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cmd := newCLICommand(ctx, cli.command)
		cmd.Env = applyProviderEnv(nil, cli.env)
		done := make(chan error, 1)
		go func() {
			_, err := runCLI(ctx, cmd, discard())
			done <- err
		}()

		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, ok := cliJobs.Load(cmd); ok {
				break
			}
			if time.Now().After(deadline) {
				cancel()
				<-done
				t.Fatal("the running CLI was never put in a job object")
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		select {
		case err := <-done:
			if err == nil {
				t.Error("runCLI succeeded after a cancel")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("runCLI did not return after cancel")
		}
		if _, ok := cliJobs.Load(cmd); ok {
			t.Error("the job object is still held after the cancel")
		}
	})
}

// processGone reports whether pid has exited, waiting for up to wait. A
// process that no longer exists cannot be opened; one that has exited but is
// still referenced by a handle is signalled.
func processGone(pid int, wait time.Duration) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid)) //nolint:gosec // a Windows pid is a DWORD
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return true
	}
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h) //nolint:errcheck // a handle only waited on
	ev, err := windows.WaitForSingleObject(h, uint32(wait.Milliseconds()))
	return err == nil && ev == windows.WAIT_OBJECT_0
}

// killGrandchild cleans up a descendant the provider failed to kill, so a
// failing test does not leave it running. It may already have exited.
func killGrandchild(t *testing.T, pid int) {
	t.Helper()
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid)) //nolint:gosec // a Windows pid is a DWORD
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return
	}
	if err != nil {
		t.Errorf("open grandchild %d: %v", pid, err)
		return
	}
	defer windows.CloseHandle(h) //nolint:errcheck // a handle only used to terminate
	if err := windows.TerminateProcess(h, 1); err != nil && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Errorf("kill grandchild %d: %v", pid, err)
	}
}
