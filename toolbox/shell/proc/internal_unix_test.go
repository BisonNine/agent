//go:build unix

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package proc

import (
	"os"
	"path/filepath"
	"testing"
)

// A restored job whose log cannot be looked at is logged and has no output.
// The log's path runs through a regular file: Unix reports that as an error
// of its own (ENOTDIR), where Windows reports the log as not there.
func TestRestoreLogUnreadable(t *testing.T) {
	m, logs := newTestManager(t)
	if err := os.WriteFile(filepath.Join(m.dir, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	j := m.restore(record{ID: "file/j0000abcd", State: StateExited})
	if !logs.has("shell job log not found") || j.out.size != 0 {
		t.Fatalf("restore: size %d, logged %v", j.out.size, logs.msgs)
	}
}
