/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package memory

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestOpen_CreatesParentDirectories verifies that Open creates the missing
// parent directories of the database. Their modes are checked on Unix
// (TestOpen_ParentDirectory).
func TestOpen_CreatesParentDirectories(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	a, err := Open(filepath.Join(dir, "s.archive.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	noErr(t, a.Close())
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("parent directory not created: %v", err)
	}
}

// TestOpen_CreateFailureUnavailable verifies that a parent that cannot be
// created makes the archive unavailable.
func TestOpen_CreateFailureUnavailable(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := Open(filepath.Join(blocker, "sub", "s.archive.db"))
	if !errors.Is(err, ErrArchiveUnavailable) {
		t.Fatalf("Open error = %v; want ErrArchiveUnavailable", err)
	}
	noErr(t, a.Close())
}
