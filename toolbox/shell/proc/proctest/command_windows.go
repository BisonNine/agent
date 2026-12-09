//go:build windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package proctest

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// Output is written with [Console]::Out and [Console]::Error, which flush
// every write, so stdout and stderr reach a shared pipe in the order they
// were written, and lines end with "\n" rather than PowerShell's "\r\n".
// Text goes out as UTF-8: a redirected console stream otherwise uses the
// OEM code page, which cannot hold most non-ASCII text. Helpers that print
// text not known in advance (input, the directory, a variable) always
// switch to UTF-8; those that print given text switch only when it is not
// ASCII, so the commonest commands stay short to read in a job list.

// utf8Out switches standard output and standard error to UTF-8.
const utf8Out = "[Console]::OutputEncoding = [Text.Encoding]::UTF8; "

// utf8For returns utf8Out when s is not ASCII.
func utf8For(s string) string {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return utf8Out
		}
	}
	return ""
}

// singleQuotes are the characters PowerShell takes as a single quote.
var singleQuotes = strings.NewReplacer(
	"'", "''",
	"\u2018", "\u2018\u2018",
	"\u2019", "\u2019\u2019",
	"\u201a", "\u201a\u201a",
	"\u201b", "\u201b\u201b",
)

// quote returns s as a single-quoted PowerShell string.
func quote(s string) string {
	return "'" + singleQuotes.Replace(s) + "'"
}

// expandable returns s as a double-quoted PowerShell string, with every
// character that string syntax would interpret escaped, and control
// characters written as escapes so they survive the command line.
func expandable(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '`', '"', '$', '\u201c', '\u201d', '\u201e':
			b.WriteRune('`')
			b.WriteRune(r)
		case '\n':
			b.WriteString("`n")
		case '\r':
			b.WriteString("`r")
		case '\t':
			b.WriteString("`t")
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Echo returns a command that prints s and a newline.
func Echo(s string) string { return utf8For(s) + "[Console]::Out.Write(" + expandable(s+"\n") + ")" }

// EchoErr returns a command that prints s and a newline on standard error.
func EchoErr(s string) string {
	return utf8For(s) + "[Console]::Error.Write(" + expandable(s+"\n") + ")"
}

// Print returns a command that prints s as it is, with no newline.
func Print(s string) string { return utf8For(s) + "[Console]::Out.Write(" + expandable(s) + ")" }

// Sleep returns a command that sleeps for the given number of seconds.
func Sleep(seconds int) string { return "Start-Sleep -Seconds " + strconv.Itoa(seconds) }

// Exit returns a command that exits with code.
func Exit(code int) string { return "exit " + strconv.Itoa(code) }

// ReadLine returns a command that waits for a line of input and discards it.
func ReadLine() string { return "$null = [Console]::In.ReadLine()" }

// ReadEcho returns a command that waits for a line of input and prints
// prefix, the line and a newline. The input is read as UTF-8.
func ReadEcho(prefix string) string {
	return "[Console]::InputEncoding = [Text.Encoding]::UTF8; " + utf8Out +
		"[Console]::Out.Write(" + expandable(prefix) + " + [Console]::In.ReadLine() + \"`n\")"
}

// CloseInput returns a command that closes its standard input: the handle
// itself, which PowerShell offers no cmdlet for.
func CloseInput() string {
	return "Add-Type -Namespace ProcTest -Name StdIn -MemberDefinition " +
		quote(`[DllImport("kernel32.dll")] public static extern IntPtr GetStdHandle(int n); `+
			`[DllImport("kernel32.dll")] public static extern bool CloseHandle(IntPtr h);`) +
		"; $null = [ProcTest.StdIn]::CloseHandle([ProcTest.StdIn]::GetStdHandle(-10))"
}

// Cd returns a command that changes the working directory to dir.
func Cd(dir string) string { return "Set-Location -LiteralPath " + quote(dir) }

// Pwd returns a command that prints the working directory and a newline.
func Pwd() string {
	return utf8Out + "[Console]::Out.Write((Get-Location -PSProvider FileSystem).ProviderPath + \"`n\")"
}

// SetEnv returns a command that sets the environment variable name to
// value for the rest of the command.
func SetEnv(name, value string) string { return "$env:" + name + " = " + quote(value) }

// EchoEnv returns a command that prints name=value, value being that of the
// environment variable name (empty when it is not set), and a newline.
func EchoEnv(name string) string {
	return utf8Out + "[Console]::Out.Write(" + expandable(name+"=") + " + $env:" + name + " + \"`n\")"
}

// Seq returns a command that prints the numbers from first to last, one a
// line.
func Seq(first, last int) string {
	return "[Console]::Out.Write(((" + strconv.Itoa(first) + ".." + strconv.Itoa(last) + ") -join \"`n\") + \"`n\")"
}

// SpawnSleeper returns a command that starts a child process that sleeps
// for 100 seconds and, without waiting for it, prints label, the child's
// process id and a newline.
func SpawnSleeper(label string) string {
	return utf8For(label) + "[Console]::Out.Write(" + expandable(label) + " + " +
		"(Start-Process powershell -ArgumentList '-NoProfile','-NonInteractive','-Command','Start-Sleep -Seconds 100' -PassThru -NoNewWindow).Id" +
		" + \"`n\")"
}
