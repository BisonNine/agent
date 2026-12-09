/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package iox

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// failCloser reports err from Close.
type failCloser struct{ err error }

func (f failCloser) Close() error { return f.err }

// bufLogger returns a debug-level text logger writing to the returned buffer.
func bufLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

func TestCloseQuietly(t *testing.T) {
	log, buf := bufLogger()
	CloseQuietly(log, failCloser{})
	if buf.Len() != 0 {
		t.Fatalf("logged on a clean close: %s", buf)
	}
	CloseQuietly(log, failCloser{err: errors.New("disk gone")})
	if !strings.Contains(buf.String(), "close failed") || !strings.Contains(buf.String(), "disk gone") {
		t.Fatalf("close error not logged: %s", buf)
	}
	// A nil logger discards rather than panicking.
	CloseQuietly(nil, failCloser{err: errors.New("x")})
}

func TestEnsureDirErrors(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDir(file, 0o700); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("EnsureDir on a file = %v, want not a directory", err)
	}
	// A path under a regular file cannot be stat'ed as missing.
	if err := EnsureDir(filepath.Join(file, "sub"), 0o700); err == nil {
		t.Fatal("EnsureDir under a file succeeded")
	}
}

func TestReadDir(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadDir(root)
	if err != nil || len(entries) != 1 || entries[0].Name() != "file" {
		t.Fatalf("ReadDir of a directory = %v, %v; want [file]", entries, err)
	}
	if _, err := ReadDir(filepath.Join(root, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadDir of a missing directory = %v, want fs.ErrNotExist", err)
	}
	if _, err := ReadDir(file); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadDir of a file = %v, want an error other than fs.ErrNotExist", err)
	}
}
