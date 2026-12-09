//go:build windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package proc

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// On Windows a job's processes are held in a Job Object, which takes the
// place of the Unix process group: the command and everything it starts
// (children cannot break away) are stopped together.
//
// The job object is not created with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, so
// as with a Unix process group, closing it (when the job has ended, or when
// this process dies) leaves any stray process alone. A handle does not
// survive a restart: New marks a job recorded as running lost, as on Unix,
// and does not try to reach its processes.
const supported = true

// stoppedExitCode is the exit code of a process ended by a stop. Windows has
// no signals and no graceful terminate, so a stop ends the job at once.
const stoppedExitCode = 1

// shellCommand runs command under PowerShell, as the simple runner does.
func shellCommand(command string) *exec.Cmd {
	return exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", command) //nolint:gosec // running the caller's command is the purpose; the caller screens it
}

// trackDirEnv names the environment variable that gives PowerShell the path
// of the end directory file (descriptors cannot be passed on Windows).
const trackDirEnv = "PROC_END_DIR_FILE"

// trackDirPrefix makes PowerShell write the file-system directory it ends
// in to the file named by trackDirEnv when it exits (also on exit N or a
// terminating error), on the command's own line so error line numbers are
// unchanged. An exit handler, unlike a try/finally around the command,
// leaves error handling and the exit code exactly as plain -Command has
// them. The file is opened sharing read and write because this process
// holds it open. A command that must begin with param, using or #requires
// cannot be prefixed and fails to parse with TrackDir; one that ends the
// process with [Environment]::Exit records no directory.
const trackDirPrefix = "$null = Register-EngineEvent PowerShell.Exiting -Action { " +
	"try { $__procF = [IO.File]::Open($env:" + trackDirEnv + ", 'Open', 'Write', 'ReadWrite'); " +
	"$__procB = [Text.Encoding]::UTF8.GetBytes((Get-Location -PSProvider FileSystem).ProviderPath); " +
	"$__procF.Write($__procB, 0, $__procB.Length); $__procF.Close() } catch {} }; "

// trackDir makes the shell write the directory it ends in to f.
func trackDir(cmd *exec.Cmd, f *os.File) {
	path, err := filepath.Abs(f.Name())
	if err != nil {
		path = f.Name()
	}
	env := cmd.Env
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = append(slices.Clip(env), trackDirEnv+"="+path)
	cmd.Args[4] = trackDirPrefix + cmd.Args[4]
}

// setProcessGroup creates the process suspended, so it cannot run (and start
// children) before startGroup has put it in its job object.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
}

// procGroup is the job object holding a job's processes.
type procGroup struct {
	mu  sync.Mutex
	job windows.Handle // 0 once released
}

// startGroup puts the started, still suspended, process in a new job object
// and lets it run. On an error the caller kills the process.
func startGroup(cmd *exec.Cmd) (*procGroup, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create job object: %w", err)
	}
	if err := assignAndResume(job, uint32(cmd.Process.Pid)); err != nil { //nolint:gosec // a Windows pid is a DWORD
		windows.CloseHandle(job) //nolint:errcheck // nothing was assigned that needs it
		return nil, err
	}
	return &procGroup{job: job}, nil
}

// assignAndResume assigns the suspended process pid to job and resumes its
// one thread.
func assignAndResume(job windows.Handle, pid uint32) error {
	p, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return fmt.Errorf("open process: %w", err)
	}
	err = windows.AssignProcessToJobObject(job, p)
	windows.CloseHandle(p) //nolint:errcheck // a handle only read from
	if err != nil {
		return fmt.Errorf("assign process to job object: %w", err)
	}
	return resumeProcess(pid)
}

// resumeProcess resumes the threads of a process created suspended.
func resumeProcess(pid uint32) error {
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
		return errors.New("resume process: no thread found")
	}
	return nil
}

// terminate and kill end every process in the job at once: Windows has no
// graceful terminate. An error means the job has already gone, which is what
// a stop wants.
func (g *procGroup) terminate() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job != 0 {
		windows.TerminateJobObject(g.job, stoppedExitCode) //nolint:errcheck // already gone
	}
}

func (g *procGroup) kill() { g.terminate() }

// jobAccounting is JOBOBJECT_BASIC_ACCOUNTING_INFORMATION.
type jobAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

// exists reports whether the job object still has processes.
func (g *procGroup) exists() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job == 0 {
		return false
	}
	var info jobAccounting
	err := windows.QueryInformationJobObject(g.job, windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil) //nolint:gosec // G103: the API takes the struct's address and size
	return err == nil && info.ActiveProcesses > 0
}

// release closes the job object once the job has ended. Processes still in
// it are left running, as they are on Unix.
func (g *procGroup) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job != 0 {
		windows.CloseHandle(g.job) //nolint:errcheck // nothing more is done with it
		g.job = 0
	}
}

// writeInput writes data to a job's input, giving up after inputTimeout.
// Pipes here are blocking and have no deadline, so a write still blocked
// then is cancelled.
func writeInput(f *os.File, data []byte) error {
	h := windows.Handle(f.Fd())
	cancelled := make(chan struct{})
	t := time.AfterFunc(inputTimeout, func() {
		windows.CancelIoEx(h, nil) //nolint:errcheck // nothing pending: the write has finished
		close(cancelled)
	})
	_, err := f.Write(data)
	if t.Stop() {
		return err
	}
	// The cancel has fired or is running: wait for it, so it never reaches
	// the handle after the caller lets the file be closed.
	<-cancelled
	if err != nil {
		return os.ErrDeadlineExceeded
	}
	return nil
}

// exitStatus returns the exit code. Windows has no signals.
func exitStatus(ps *os.ProcessState) (int, string) {
	if ps == nil {
		return -1, ""
	}
	return ps.ExitCode(), ""
}
