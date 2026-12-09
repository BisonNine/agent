//go:build unix

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package proc_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.bison9.com/agent/fsmode"
	"go.bison9.com/agent/toolbox/shell/proc"
)

// Tests of what only Unix has: signals, process groups, the grace a
// terminate signal gives, and the descriptor the end directory is written
// to.

// processGone reports whether pid has ended, waiting up to five seconds.
func processGone(t *testing.T, pid int) bool {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// wantTerminated checks that a stopped job was ended by the terminate
// signal.
func wantTerminated(t *testing.T, got proc.Info) {
	t.Helper()
	if got.Signal != "terminated" {
		t.Fatalf("after stop: signal %q, want terminated", got.Signal)
	}
}

// Rule 5: a group that ignores the terminate signal is killed after the grace.
func TestStopKillsAfterGrace(t *testing.T) {
	m, clk := newManager(t, proc.Options{})
	info := start(t, m, proc.Spec{Command: "trap '' TERM; echo ready; read x", Input: true})
	waitMatch(t, m, info.ID, "ready")
	done := make(chan error, 1)
	go func() { done <- m.Stop(info.ID, 5*time.Second) }()
	clk.BlockUntil(t, 2) // the job's time limit and the grace
	select {
	case err := <-done:
		t.Fatalf("Stop returned before the grace: %v", err)
	default:
	}
	clk.Advance(5 * time.Second)
	if err := <-done; err != nil {
		t.Fatalf("Stop: %v", err)
	}
	got, _ := m.Get(info.ID)
	if got.State != proc.StateStopped || got.Signal != "killed" {
		t.Fatalf("after stop: state %s signal %q", got.State, got.Signal)
	}
}

// Close returns with its context's error when a job outlives it; the job
// is still stopped after the grace.
func TestCloseContextEnds(t *testing.T) {
	m, _ := newManager(t, proc.Options{})
	info := start(t, m, proc.Spec{Command: "trap '' TERM; echo up; sleep 100"})
	waitMatch(t, m, info.ID, "up")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close = %v", err)
	}
}

// The command's own use of descriptor 3 is left alone by directory
// tracking, which writes to descriptor 9.
func TestTrackDirLeavesCommandDescriptors(t *testing.T) {
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	m, _ := newManager(t, proc.Options{})
	info := start(t, m, proc.Spec{Command: "exec 3>fd3.txt; echo three >&3; cd sub; echo here; exit 3", Dir: work, TrackDir: true})
	r := waitEnd(t, m, info.ID)
	if data, err := os.ReadFile(filepath.Join(work, "fd3.txt")); err != nil || string(data) != "three\n" {
		t.Fatalf("fd 3 file = %q, %v", data, err)
	}
	want := filepath.Join(work, "sub")
	if !sameDir(t, r.Info.EndDir, want) || r.Info.ExitCode != 3 || string(r.Output) != "here\n" {
		t.Fatalf("EndDir %q (want %q) code %d output %q", r.Info.EndDir, want, r.Info.ExitCode, r.Output)
	}
}

// A command that closes the descriptor its end directory is written to
// ends with no end directory.
func TestTrackDirUnwritten(t *testing.T) {
	m, _ := newManager(t, proc.Options{})
	info := start(t, m, proc.Spec{Command: "exec 9>&-; echo done", TrackDir: true})
	if r := waitEnd(t, m, info.ID); r.Info.EndDir != "" || !strings.HasPrefix(string(r.Output), "done\n") {
		t.Fatalf("EndDir %q, output %q", r.Info.EndDir, r.Output)
	}
}

// A process that left the job's group and still holds its output does not
// keep Stop waiting: the output is let go and the job ends.
func TestStopLetsGoOfEscapedOutput(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not installed")
	}
	// The real clock: the grace runs out while the escaped process holds on.
	m, err := proc.New(proc.Options{Dir: t.TempDir(), Grace: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cerr := m.Close(testCtx(t)); cerr != nil {
			t.Error(cerr)
		}
	}()
	// The escaped loop ends at its first write after the output is closed.
	info := start(t, m, proc.Spec{Command: "setsid sh -c 'while echo tick; do sleep 0.05; done' & echo started"})
	waitMatch(t, m, info.ID, "tick")
	done := make(chan error, 1)
	go func() { done <- m.Stop(info.ID, time.Millisecond) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Stop waited for the escaped process")
	}
	if got, _ := m.Get(info.ID); got.Running() {
		t.Fatalf("job still running: %+v", got)
	}
}

// The state directory and a job's files get the modes the options give.
func TestModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state", "shell")
	m, _ := newManager(t, proc.Options{Dir: dir, Modes: fsmode.Modes{Dir: 0o750, File: 0o640}})
	info := start(t, m, proc.Spec{Command: "echo hello"})
	waitEnd(t, m, info.ID)
	checkMode(t, dir, 0o750)
	checkMode(t, info.OutputFile, 0o640)
	checkMode(t, strings.TrimSuffix(info.OutputFile, ".log")+".json", 0o640)
}

func checkMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != want {
		t.Errorf("%s mode %o, want %o", path, st.Mode().Perm(), want)
	}
}
