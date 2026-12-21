/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package shell

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"go.bison9.com/agent/toolbox/shell/proc"
	"go.bison9.com/agent/toolspec"
)

// waitDelay bounds how long the simple runner waits for output after the
// command was killed (a child may still hold it open).
const waitDelay = 2 * time.Second

// runSimple runs a command and waits for it, for platforms without jobs:
// output is kept in memory (head and tail), and the command is killed at
// the timeout.
func (t *Tools) runSimple(ctx context.Context, command, dir string, env []string, timeout time.Duration) *toolspec.Result {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, "sh", "-c", command) //nolint:gosec // running the caller's command is the purpose; the guard screened it
	cmd.Dir = dir
	cmd.Env = env
	cmd.WaitDelay = waitDelay
	buf := &headTail{}
	cmd.Stdout = buf
	cmd.Stderr = buf
	err := cmd.Run()

	data, gaps := buf.bytes(), buf.gaps()
	if errors.Is(cctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return userResult(func(forModel bool) string {
			return fmt.Sprintf("Command timed out after %s and was stopped.\nOutput:\n%s", human(timeout), render(data, gaps, forModel))
		}, true)
	}
	var exitErr *exec.ExitError
	tail := ""
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		tail = fmt.Sprintf("\nExit code: %d", exitErr.ExitCode())
	default:
		tail = fmt.Sprintf("\nfailed to run command: %v", err)
	}
	return userResult(func(forModel bool) string { return render(data, gaps, forModel) + tail }, err != nil)
}

// headTail keeps the first and the last bytes written to it, bounded to
// resultLimit, and counts what it left out. os/exec writes to it from one
// goroutine at a time when it is both Stdout and Stderr.
type headTail struct {
	head, tail []byte
	total      int64
}

const (
	headKeep = resultLimit * 3 / 10
	tailKeep = resultLimit - headKeep
)

func (h *headTail) Write(p []byte) (int, error) {
	h.total += int64(len(p))
	rest := p
	if room := headKeep - len(h.head); room > 0 {
		n := min(room, len(rest))
		h.head = append(h.head, rest[:n]...)
		rest = rest[n:]
	}
	h.tail = append(h.tail, rest...)
	if len(h.tail) > 2*tailKeep {
		h.tail = append(h.tail[:0], h.tail[len(h.tail)-tailKeep:]...)
	}
	return len(p), nil
}

func (h *headTail) bytes() []byte {
	tail := h.keptTail()
	out := append([]byte{}, h.head...)
	if omitted := h.omitted(); omitted > 0 {
		out = append(out, proc.OmittedLine(omitted)...)
	}
	return append(out, tail...)
}

// gaps is where bytes holds the omitted line, if anywhere.
func (h *headTail) gaps() []proc.Gap {
	omitted := h.omitted()
	if omitted <= 0 {
		return nil
	}
	return []proc.Gap{{Start: len(h.head), End: len(h.head) + len(proc.OmittedLine(omitted))}}
}

func (h *headTail) keptTail() []byte {
	if len(h.tail) > tailKeep {
		return h.tail[len(h.tail)-tailKeep:]
	}
	return h.tail
}

func (h *headTail) omitted() int64 { return h.total - int64(len(h.head)+len(h.keptTail())) }
