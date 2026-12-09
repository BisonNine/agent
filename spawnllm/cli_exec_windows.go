//go:build windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package spawnllm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// On Windows the CLI and everything it spawns (MCP servers, shells) are held
// in a Job Object, which takes the place of the Unix process group. The CLI
// is created suspended and resumed only once it is in the job, so nothing it
// starts can escape it. Windows has no graceful terminate: cancelling ends
// the whole job at once. The job object is not created with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, so closing it after a normal run leaves
// any survivor alone, as on Unix.

// cliJobs maps a running command to its job object, from
// startCLIProcessGroup to releaseCLIProcessGroup.
var cliJobs sync.Map // *exec.Cmd -> windows.Handle

// cliJob returns cmd's job object, if it has one.
func cliJob(cmd *exec.Cmd) (windows.Handle, bool) {
	v, ok := cliJobs.Load(cmd)
	if !ok {
		return 0, false
	}
	job, ok := v.(windows.Handle)
	return job, ok
}

// cliCancelledExitCode is the exit code of processes ended by a cancel.
const cliCancelledExitCode = 1

// setCLIProcessGroup creates the CLI suspended (startCLIProcessGroup puts it
// in its job object and resumes it) and makes context cancellation terminate
// the whole job. Before the job exists, only the CLI itself is killed.
func setCLIProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	cmd.Cancel = func() error {
		if job, ok := cliJob(cmd); ok {
			if err := windows.TerminateJobObject(job, cliCancelledExitCode); err == nil {
				return nil
			}
		}
		return cmd.Process.Kill()
	}
}

// startCLIProcessGroup puts the started, suspended CLI in a new job object
// and resumes it. If the job cannot be set up the CLI runs without one, so
// a cancel ends only the CLI; if it cannot be resumed it is killed, and Wait
// reports it. Neither is logged once ctx is done: a cancel that killed the
// CLI just after its start causes both.
func startCLIProcessGroup(ctx context.Context, cmd *exec.Cmd, log *slog.Logger) {
	pid := uint32(cmd.Process.Pid) //nolint:gosec // a Windows pid is a DWORD
	if job, err := newCLIJob(pid); err != nil {
		if ctx.Err() == nil {
			log.Warn("cli runs without a job object; a cancel will not reach its descendants",
				"command", cmd.Path, "pid", pid, "error", err.Error())
		}
	} else {
		cliJobs.Store(cmd, job)
	}
	if err := resumeCLIProcess(pid); err != nil {
		if ctx.Err() == nil {
			log.Warn("cli could not be resumed; killing it", "command", cmd.Path, "pid", pid, "error", err.Error())
		}
		cmd.Process.Kill() //nolint:errcheck // Wait reports how it ended
	}
}

// newCLIJob creates a job object and assigns the process pid to it.
func newCLIJob(pid uint32) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create job object: %w", err)
	}
	p, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		windows.CloseHandle(job) //nolint:errcheck // nothing was assigned that needs it
		return 0, fmt.Errorf("open process: %w", err)
	}
	err = windows.AssignProcessToJobObject(job, p)
	windows.CloseHandle(p) //nolint:errcheck // a handle only read from
	if err != nil {
		windows.CloseHandle(job) //nolint:errcheck // nothing was assigned that needs it
		return 0, fmt.Errorf("assign process to job object: %w", err)
	}
	return job, nil
}

// resumeCLIProcess resumes the threads of a process created suspended.
func resumeCLIProcess(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("list threads: %w", err)
	}
	defer windows.CloseHandle(snap) //nolint:errcheck // a handle only read from
	te := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	resumed := false
	for err = windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID != pid {
			continue
		}
		th, oerr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, te.ThreadID)
		if oerr != nil {
			return fmt.Errorf("open thread: %w", oerr)
		}
		_, rerr := windows.ResumeThread(th)
		windows.CloseHandle(th) //nolint:errcheck // a handle only used to resume
		if rerr != nil {
			return fmt.Errorf("resume thread: %w", rerr)
		}
		resumed = true
	}
	if !resumed {
		return errors.New("no thread found")
	}
	return nil
}

// killCLIProcessGroup terminates every process left in the CLI's job object.
func killCLIProcessGroup(cmd *exec.Cmd, log *slog.Logger) {
	job, ok := cliJob(cmd)
	if !ok {
		return
	}
	if err := windows.TerminateJobObject(job, cliCancelledExitCode); err != nil {
		log.Debug("killing CLI job object", "pid", cmd.Process.Pid, "error", err.Error())
	}
}

// releaseCLIProcessGroup closes the CLI's job object once Wait has returned
// (so Cancel can no longer use it).
func releaseCLIProcessGroup(cmd *exec.Cmd) {
	v, ok := cliJobs.LoadAndDelete(cmd)
	if !ok {
		return
	}
	if job, ok := v.(windows.Handle); ok {
		windows.CloseHandle(job) //nolint:errcheck // nothing more is done with it
	}
}
