//go:build !unix && !windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package proc

import (
	"os"
	"os/exec"
)

// Jobs need Unix process groups or Windows job objects; Start refuses
// elsewhere.
const supported = false

func shellCommand(command string) *exec.Cmd {
	return exec.Command("sh", "-c", command) //nolint:gosec // never started: Start refuses first
}

func trackDir(*exec.Cmd, *os.File) {}

func setProcessGroup(*exec.Cmd) {}

type procGroup struct{}

func startGroup(*exec.Cmd) (*procGroup, error) { return &procGroup{}, nil }

func (*procGroup) terminate() {}

func (*procGroup) kill() {}

func (*procGroup) exists() bool { return false }

func (*procGroup) release() {}

func writeInput(f *os.File, data []byte) error {
	_, err := f.Write(data)
	return err
}

func exitStatus(ps *os.ProcessState) (int, string) {
	if ps == nil {
		return -1, ""
	}
	return ps.ExitCode(), ""
}
