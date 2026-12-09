//go:build !windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package proctest

import (
	"strconv"
	"strings"
)

// quote returns s as a single-quoted sh word.
func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Echo returns a command that prints s and a newline.
func Echo(s string) string { return `printf '%s\n' ` + quote(s) }

// EchoErr returns a command that prints s and a newline on standard error.
func EchoErr(s string) string { return Echo(s) + " >&2" }

// Print returns a command that prints s as it is, with no newline.
func Print(s string) string { return `printf '%s' ` + quote(s) }

// Sleep returns a command that sleeps for the given number of seconds.
func Sleep(seconds int) string { return "sleep " + strconv.Itoa(seconds) }

// Exit returns a command that exits with code.
func Exit(code int) string { return "exit " + strconv.Itoa(code) }

// ReadLine returns a command that waits for a line of input and discards it.
func ReadLine() string { return "read -r line" }

// ReadEcho returns a command that waits for a line of input and prints
// prefix, the line and a newline.
func ReadEcho(prefix string) string {
	return `read -r line; printf '%s%s\n' ` + quote(prefix) + ` "$line"`
}

// CloseInput returns a command that closes its standard input.
func CloseInput() string { return "exec 0<&-" }

// Cd returns a command that changes the working directory to dir.
func Cd(dir string) string { return "cd " + quote(dir) }

// Pwd returns a command that prints the working directory and a newline.
func Pwd() string { return "pwd" }

// SetEnv returns a command that sets the environment variable name to
// value for the rest of the command.
func SetEnv(name, value string) string { return "export " + name + "=" + quote(value) }

// EchoEnv returns a command that prints name=value, value being that of the
// environment variable name (empty when it is not set), and a newline.
func EchoEnv(name string) string {
	return `printf '%s=%s\n' ` + quote(name) + ` "${` + name + `-}"`
}

// Seq returns a command that prints the numbers from first to last, one a
// line.
func Seq(first, last int) string {
	return "seq " + strconv.Itoa(first) + " " + strconv.Itoa(last)
}

// SpawnSleeper returns a command that starts a child process that sleeps
// for 100 seconds and, without waiting for it, prints label, the child's
// process id and a newline.
func SpawnSleeper(label string) string {
	return `sleep 100 & printf '%s%d\n' ` + quote(label) + ` "$!"`
}
