//go:build windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package proc_test

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"go.bison9.com/agent/toolbox/shell/proc"
)

// Tests of what only Windows has: job objects, which take nested children
// with them, and the PowerShell exit handler that records the end
// directory.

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

// wantTerminated checks that a stopped job was ended by terminating its job
// object: Windows has no signals, and the processes exit with code 1.
func wantTerminated(t *testing.T, got proc.Info) {
	t.Helper()
	if got.Signal != "" || got.ExitCode != 1 {
		t.Fatalf("after stop: signal %q code %d, want no signal and code 1", got.Signal, got.ExitCode)
	}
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

// A stop ends the whole job object, grandchildren included.
func TestWindowsStopEndsGrandchild(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	inner := encodedCommand("(Start-Process ping.exe -ArgumentList '-n 100 127.0.0.1' -PassThru -NoNewWindow).Id | " +
		"Set-Content -Path $env:GRANDCHILD_PID_FILE; Start-Sleep 100")
	m, _ := newManager(t, proc.Options{})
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

// PowerShell's exit handler records the end directory when the command
// runs to its end, and when an error in it does not end it (PowerShell goes
// on to the next statement). Ending with exit N is in the shared
// TestTrackDirRecordsWhereCommandEnded.
func TestWindowsTrackDir(t *testing.T) {
	tests := []struct {
		name     string
		command  string
		wantCode int
		wantOut  string
	}{
		{name: "cd", command: "cd sub; echo here", wantCode: 0, wantOut: "here"},
		{name: "error mid-command", command: "cd sub; 1/0; echo after", wantCode: 0, wantOut: "after"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			work := t.TempDir()
			sub := filepath.Join(work, "sub")
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			m, _ := newManager(t, proc.Options{})
			info := start(t, m, proc.Spec{Command: tt.command, Dir: work, TrackDir: true})
			r := waitEnd(t, m, info.ID)
			if !sameDir(t, r.Info.EndDir, sub) || r.Info.ExitCode != tt.wantCode || !strings.Contains(string(r.Output), tt.wantOut) {
				t.Fatalf("EndDir %q (want %q) code %d (want %d) output %q", r.Info.EndDir, sub, r.Info.ExitCode, tt.wantCode, r.Output)
			}
		})
	}
}
