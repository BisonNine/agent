//go:build windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package proc_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"go.bison9.com/agent/toolbox/shell/proc"
)

// testCtx bounds a blocking call in real time, so a broken test fails
// instead of hanging.
func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// newManager returns a manager on the real clock: on Windows a stop ends a
// job at once, so no grace has to pass.
func newManager(t *testing.T) *proc.Manager {
	t.Helper()
	m, err := proc.New(proc.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if err := m.Close(testCtx(t)); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return m
}

func start(t *testing.T, m *proc.Manager, spec proc.Spec) proc.Info {
	t.Helper()
	if spec.Owner == "" {
		spec.Owner = "alice"
	}
	info, err := m.Start(context.Background(), spec)
	if err != nil {
		t.Fatalf("Start(%q): %v", spec.Command, err)
	}
	return info
}

// waitEnd waits for the job to end and returns the result.
func waitEnd(t *testing.T, m *proc.Manager, id string) proc.WaitResult {
	t.Helper()
	r, err := m.Wait(testCtx(t), id, proc.Until{})
	if err != nil {
		t.Fatalf("Wait(%s): %v", id, err)
	}
	if r.Reason != proc.ReasonEnded {
		t.Fatalf("Wait(%s) reason = %s, want ended", id, r.Reason)
	}
	return r
}

func waitMatch(t *testing.T, m *proc.Manager, id, pattern string) proc.WaitResult {
	t.Helper()
	r, err := m.Wait(testCtx(t), id, proc.Until{Match: regexp.MustCompile(pattern)})
	if err != nil {
		t.Fatalf("Wait(%s, %q): %v", id, pattern, err)
	}
	if r.Reason != proc.ReasonMatch {
		t.Fatalf("Wait(%s, %q) reason = %s, output %q", id, pattern, r.Reason, r.Output)
	}
	return r
}

// sameDir reports whether a and b name the same directory (a temporary
// directory may be given in its short 8.3 form).
func sameDir(t *testing.T, a, b string) bool {
	t.Helper()
	sa, err := os.Stat(a)
	if err != nil {
		return false
	}
	sb, err := os.Stat(b)
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(sa, sb)
}

// encodedCommand returns script as a PowerShell -EncodedCommand argument,
// so it can be nested without quoting.
func encodedCommand(script string) string {
	var buf bytes.Buffer
	for _, u := range utf16.Encode([]rune(script)) {
		binary.Write(&buf, binary.LittleEndian, u) //nolint:errcheck // a bytes.Buffer does not fail
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// processGone reports whether pid has ended, waiting up to five seconds.
func processGone(t *testing.T, pid int) bool {
	t.Helper()
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid)) //nolint:gosec // a Windows pid is a DWORD
	if err != nil {
		return true // no such process
	}
	defer windows.CloseHandle(h) //nolint:errcheck // a handle only waited on
	ev, err := windows.WaitForSingleObject(h, 5000)
	if err != nil {
		t.Fatalf("wait for %d: %v", pid, err)
	}
	return ev == windows.WAIT_OBJECT_0
}

func TestWindowsJobExitCode(t *testing.T) {
	m := newManager(t)
	info := start(t, m, proc.Spec{Command: "echo hi; exit 4"})
	r := waitEnd(t, m, info.ID)
	if r.Info.State != proc.StateExited || r.Info.ExitCode != 4 || r.Info.Signal != "" || !strings.Contains(string(r.Output), "hi") {
		t.Fatalf("state %s code %d signal %q output %q", r.Info.State, r.Info.ExitCode, r.Info.Signal, r.Output)
	}
}

// A stop ends the whole job object, grandchildren included.
func TestWindowsStopEndsGrandchild(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	inner := encodedCommand("(Start-Process ping.exe -ArgumentList '-n 100 127.0.0.1' -PassThru -NoNewWindow).Id | " +
		"Set-Content -Path $env:GRANDCHILD_PID_FILE; Start-Sleep 100")
	m := newManager(t)
	info := start(t, m, proc.Spec{
		Command: "Start-Process powershell -ArgumentList '-NoProfile','-NonInteractive','-EncodedCommand','" + inner + "' -NoNewWindow; " +
			"echo started; Start-Sleep 100",
		Env: append(os.Environ(), "GRANDCHILD_PID_FILE="+pidFile),
	})
	waitMatch(t, m, info.ID, "started")

	var pid int
	deadline := time.Now().Add(20 * time.Second)
	for pid == 0 && time.Now().Before(deadline) {
		if data, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
		if pid == 0 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if pid == 0 {
		t.Fatal("grandchild pid not written")
	}

	if err := m.Stop(info.ID, time.Second); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	got, _ := m.Get(info.ID)
	if got.State != proc.StateStopped || got.StopReason != proc.StopRequested || got.ExitCode != 1 {
		t.Fatalf("after stop: state %s reason %q code %d", got.State, got.StopReason, got.ExitCode)
	}
	if !processGone(t, pid) {
		t.Errorf("grandchild %d still running after stop", pid)
	}
}

func TestWindowsTrackDir(t *testing.T) {
	tests := []struct {
		name     string
		command  string
		wantCode int
		wantOut  string
	}{
		{name: "cd", command: "cd sub; echo here", wantCode: 0, wantOut: "here"},
		{name: "exit N", command: "cd sub; echo here; exit 3", wantCode: 3, wantOut: "here"},
		{name: "error mid-command", command: "cd sub; 1/0; echo after", wantCode: 0, wantOut: "after"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			work := t.TempDir()
			sub := filepath.Join(work, "sub")
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			m := newManager(t)
			info := start(t, m, proc.Spec{Command: tt.command, Dir: work, TrackDir: true})
			r := waitEnd(t, m, info.ID)
			if !sameDir(t, r.Info.EndDir, sub) || r.Info.ExitCode != tt.wantCode || !strings.Contains(string(r.Output), tt.wantOut) {
				t.Fatalf("EndDir %q (want %q) code %d (want %d) output %q", r.Info.EndDir, sub, r.Info.ExitCode, tt.wantCode, r.Output)
			}
		})
	}
}

// A write to a job that does not read its input gives up after the input
// timeout instead of blocking.
func TestWindowsWriteToJobNotReading(t *testing.T) {
	m := newManager(t)
	info := start(t, m, proc.Spec{Command: "echo ready; Start-Sleep 100", Input: true})
	waitMatch(t, m, info.ID, "ready")
	done := make(chan error, 1)
	go func() { done <- m.Write(info.ID, make([]byte, 4<<20)) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not reading") {
			t.Fatalf("Write: %v, want the job is not reading its input", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Write did not give up")
	}
}
