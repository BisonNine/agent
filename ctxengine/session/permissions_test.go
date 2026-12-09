/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package session

import (
	"os"
	"path/filepath"
	"testing"
)

// TestNewSQLiteStore_NotADirectory verifies that a dir that exists but is not
// a directory is an error.
func TestNewSQLiteStore_NotADirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := NewSQLiteStore(path)
	if err == nil {
		noErr(t, s.Close())
		t.Fatal("NewSQLiteStore succeeded on a regular file; want an error")
	}
	if want := "session: " + path + " is not a directory"; err.Error() != want {
		t.Errorf("error = %q; want %q", err, want)
	}
}
