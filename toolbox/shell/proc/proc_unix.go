//go:build unix

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package proc

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const supported = true

// shellCommand runs command under sh.
func shellCommand(command string) *exec.Cmd {
	return exec.Command("sh", "-c", command) //nolint:gosec // running the caller's command is the purpose; the caller screens it
}

// trackDirPrefix makes sh print its working directory to descriptor 9 when
// the command exits, on the command's own line so error line numbers are
// unchanged. A high descriptor keeps clear of the ones scripts redirect.
const trackDirPrefix = "trap 'pwd >&9' EXIT; "

// trackDirFD is the descriptor the end directory is written to.
const trackDirFD = 9

// trackDir makes the shell write the directory it ends in to f.
func trackDir(cmd *exec.Cmd, f *os.File) {
	// ExtraFiles[i] is descriptor 3+i; nil entries are closed in the child.
	cmd.ExtraFiles = make([]*os.File, trackDirFD-2)
	cmd.ExtraFiles[trackDirFD-3] = f
	cmd.Args[2] = trackDirPrefix + cmd.Args[2]
}

// setProcessGroup puts the command in a process group of its own, so a
// stop reaches everything it started.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// procGroup is a job's process group; its id is the shell's pid.
type procGroup struct {
	pid int
}

// startGroup returns the group of the started command.
func startGroup(cmd *exec.Cmd) (*procGroup, error) {
	return &procGroup{pid: cmd.Process.Pid}, nil
}

// terminate and kill signal the whole group. An error means the group has
// already gone, which is what a stop wants.
func (g *procGroup) terminate() {
	syscall.Kill(-g.pid, syscall.SIGTERM) //nolint:errcheck // ESRCH: already gone
}

func (g *procGroup) kill() {
	syscall.Kill(-g.pid, syscall.SIGKILL) //nolint:errcheck // ESRCH: already gone
}

// exists reports whether the process group still has members.
func (g *procGroup) exists() bool {
	err := syscall.Kill(-g.pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// release has nothing to free for a process group.
func (g *procGroup) release() {}

// writeInput writes data to a job's input, giving up after inputTimeout.
func writeInput(f *os.File, data []byte) error {
	if err := f.SetWriteDeadline(time.Now().Add(inputTimeout)); err != nil {
		return os.ErrClosed
	}
	_, err := f.Write(data)
	return err
}

// exitStatus returns the exit code, or -1 and the signal's name when a
// signal ended the process.
func exitStatus(ps *os.ProcessState) (int, string) {
	if ps == nil {
		return -1, ""
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return -1, ws.Signal().String()
	}
	return ps.ExitCode(), ""
}
