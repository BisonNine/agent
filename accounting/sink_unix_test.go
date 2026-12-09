//go:build unix

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package accounting

import (
	"os"
	"path/filepath"
	"testing"

	"go.bison9.com/agent/fsmode"
)

func TestStartCreatesPrivateFile(t *testing.T) {
	dir := startSink(t)
	Report(testRecord("alice", 1))
	if err := Close(); err != nil {
		t.Fatal(err)
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := di.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("directory mode = %v, want no group or other access", perm)
	}
	fi, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("file mode = %v, want no group or other access", perm)
	}
	if got := readLines(t, dir); len(got) != 1 || got[0].Agent != "alice" {
		t.Errorf("records = %+v", got)
	}
}

// TestStartFileModes checks the modes Start gives what it creates, with and
// without WithFileModes, and that the umask does not alter them.
func TestStartFileModes(t *testing.T) {
	tests := []struct {
		name     string
		opts     []Option
		wantDir  os.FileMode
		wantFile os.FileMode
	}{
		{name: "default", wantDir: 0o700, wantFile: 0o600},
		{name: "nil option ignored", opts: []Option{nil}, wantDir: 0o700, wantFile: 0o600},
		{name: "zero modes keep the default", opts: []Option{WithFileModes(fsmode.Modes{})}, wantDir: 0o700, wantFile: 0o600},
		{name: "both set", opts: []Option{WithFileModes(fsmode.Modes{Dir: 0o750, File: 0o640})}, wantDir: 0o750, wantFile: 0o640},
		{name: "file only", opts: []Option{WithFileModes(fsmode.Modes{File: 0o640})}, wantDir: 0o700, wantFile: 0o640},
		// A usual umask (022) strips group write; the chmod restores it.
		{name: "umask overridden", opts: []Option{WithFileModes(fsmode.Modes{Dir: 0o770, File: 0o660})}, wantDir: 0o770, wantFile: 0o660},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "acct")
			if err := Start(dir, tt.opts...); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if err := Close(); err != nil {
				t.Fatal(err)
			}
			if got := statPerm(t, dir); got != tt.wantDir {
				t.Errorf("directory mode = %v, want %v", got, tt.wantDir)
			}
			if got := statPerm(t, filepath.Join(dir, FileName)); got != tt.wantFile {
				t.Errorf("file mode = %v, want %v", got, tt.wantFile)
			}
		})
	}
}

// TestStartKeepsExistingModes checks that an existing directory and file
// keep their modes whatever WithFileModes says, and that the file is
// appended to.
func TestStartKeepsExistingModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "acct")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Start(dir, WithFileModes(fsmode.Modes{Dir: 0o700, File: 0o600})); err != nil {
		t.Fatalf("Start: %v", err)
	}
	Report(testRecord("alice", 1))
	if err := Close(); err != nil {
		t.Fatal(err)
	}
	if got := statPerm(t, dir); got != 0o755 {
		t.Errorf("directory mode = %v, want 0755 kept", got)
	}
	if got := statPerm(t, path); got != 0o644 {
		t.Errorf("file mode = %v, want 0644 kept", got)
	}
	if got := readLines(t, dir); len(got) != 1 || got[0].Agent != "alice" {
		t.Errorf("records = %+v", got)
	}
}

func statPerm(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}
