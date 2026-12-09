/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package proctest

import "strings"

// The functions in this package that return a command give it in the shell
// a job runs in: sh on Unix, PowerShell on Windows. Output they print ends
// lines with a bare newline on both, so tests can compare it exactly.

// Join returns the commands run one after another.
func Join(commands ...string) string {
	return strings.Join(commands, "; ")
}
