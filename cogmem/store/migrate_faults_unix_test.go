//go:build unix

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

// cogmem - Cognitive Memory
// License: MIT

package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Open reports a directory it cannot write or list.
func TestOpenReportsUnwritableDirectory(t *testing.T) {
	// These cases depend on directory modes, which root ignores.
	if os.Geteuid() == 0 {
		t.Skip("permissions are not enforced for root")
	}
	dir := t.TempDir()

	ro := filepath.Join(dir, "ro")
	if err := os.Mkdir(ro, 0o500); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o700) })
	if _, err := Open(filepath.Join(ro, "test.cogmem.db")); err == nil || !strings.Contains(err.Error(), "create database file") {
		t.Errorf("read-only directory: %v", err)
	}

	// Writable but not listable: the file can be created, but the snapshots
	// beside it cannot be found to give them the file mode.
	wx := filepath.Join(dir, "wx")
	if err := os.Mkdir(wx, 0o300); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(wx, 0o700) })
	if _, err := Open(filepath.Join(wx, "test.cogmem.db")); err == nil || !strings.Contains(err.Error(), "list snapshots") {
		t.Errorf("unlistable directory: %v", err)
	}
}

// A snapshot beside a bare file name is found in the current directory and
// given the file mode.
func TestOpenBareFileName_SnapshotMode(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	snap := "test.cogmem.db.pre-v3.db"
	if err := os.WriteFile(snap, []byte("x"), 0o644); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
	s, err := Open("test.cogmem.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	_ = s.Close()
	if fi, _ := os.Stat(snap); fi.Mode().Perm() != DefaultFilePermissions {
		t.Errorf("snapshot mode = %v, want %v", fi.Mode().Perm(), DefaultFilePermissions)
	}
}
