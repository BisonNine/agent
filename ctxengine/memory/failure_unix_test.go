//go:build unix

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package memory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readOnlyDir makes dir unwritable for the test and restores it afterwards.
func readOnlyDir(t *testing.T, dir string) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	noErr(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { noErr(t, os.Chmod(dir, 0o700)) })
}

func TestDelete_ReadOnlyDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.archive.db")
	a, err := Open(path)
	noErr(t, err)
	readOnlyDir(t, dir)
	if err := a.Delete(); err == nil {
		t.Error("Delete reported success for a file it could not remove")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("file gone after a failed Delete: %v", err)
	}
}

func TestDeleteSession_ReadOnlyDirectory(t *testing.T) {
	dir := t.TempDir()
	writeSession(t, dir, "alice", "hello")
	readOnlyDir(t, dir)
	err := DeleteSession(dir, "alice")
	if err == nil || !strings.Contains(err.Error(), "delete session") {
		t.Errorf("DeleteSession error = %v, want a delete error", err)
	}
}

func TestOpen_UnwritableDirectory(t *testing.T) {
	dir := t.TempDir()
	readOnlyDir(t, dir)
	path := filepath.Join(dir, "s.archive.db")
	if _, err := Open(path); !errors.Is(err, ErrArchiveUnavailable) {
		t.Errorf("Open error = %v, want ErrArchiveUnavailable", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("Stat = %v, want the file not created", err)
	}
}

func TestLegacySummaries_UnreadableFileIgnored_NoReadPermission(t *testing.T) {
	checkLegacySummariesIgnored(t, func(t *testing.T, legacy string) {
		t.Helper()
		if os.Getuid() == 0 {
			t.Skip("root ignores file permissions")
		}
		noErr(t, os.WriteFile(legacy, []byte("{}\n"), 0o000))
	})
}

// TestListSessions_UnreadablePermissions is TestListSessions_UnreadableArchive
// for an archive or directory whose mode denies access.
func TestListSessions_UnreadablePermissions(t *testing.T) {
	checkUnreadableArchive(t, []unreadableArchiveCase{
		{"unreadable file", func(t *testing.T, _, path string) {
			t.Helper()
			if os.Getuid() == 0 {
				t.Skip("root ignores file permissions")
			}
			noErr(t, os.Chmod(path, 0))
		}, []string{"alice"}, 1},
		// A WAL archive cannot be read without creating its -shm file.
		{"read-only directory", func(t *testing.T, dir, _ string) {
			t.Helper()
			readOnlyDir(t, dir)
		}, nil, 2},
		// The names can be listed but no file in it can be reached.
		{"unsearchable directory", func(t *testing.T, dir, _ string) {
			t.Helper()
			if os.Getuid() == 0 {
				t.Skip("root ignores directory permissions")
			}
			noErr(t, os.Chmod(dir, 0o600))
			t.Cleanup(func() { noErr(t, os.Chmod(dir, 0o700)) })
		}, nil, 2},
	})
}
