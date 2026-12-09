//go:build unix

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package kb

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"go.bison9.com/agent/fsmode"
)

// skipAsRoot skips a test that relies on permissions being enforced.
func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permissions are not enforced for root")
	}
}

// chmod sets a mode for the test and restores 0700 after it.
func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, 0o700); err != nil {
			t.Error(err)
		}
	})
}

func TestUnreadableDirectoryIsAFailure(t *testing.T) {
	skipAsRoot(t)
	f := newFixture(t)
	// "zsub" is walked after "y", so Verify reaches y's include first.
	f.put("zsub/x", Frontmatter{"type": "Note"}, "text\n")
	f.put("y", Frontmatter{"type": "Note", IncludeKey: []any{"zsub/x"}}, "")
	chmod(t, filepath.Join(f.notes, "zsub"), 0o000)
	checks := map[string]func() error{
		"get":     func() error { _, err := f.s.Get(f.ctx, f.r, "notes", "zsub/x"); return err },
		"include": func() error { _, err := f.s.Get(f.ctx, f.r, "notes", "y"); return err },
		"put": func() error {
			_, err := f.s.Put(f.ctx, f.r, "notes", "zsub/z", Frontmatter{"type": "Note"}, "")
			return err
		},
		"put include": func() error {
			_, err := f.s.Put(f.ctx, f.r, "notes", "z", Frontmatter{"type": "Note", IncludeKey: []any{"zsub/x"}}, "")
			return err
		},
		"search": func() error { _, err := f.s.Search(f.ctx, f.r, "notes", "text", 0); return err },
		"verify": func() error { _, err := f.s.Verify(f.ctx, f.r, "notes"); return err },
	}
	for name, op := range checks {
		err := op()
		if err == nil || sentinel(err) {
			t.Errorf("%s over an unreadable directory = %v, want a failure", name, err)
		}
		noHostPath(t, err, f.dir)
	}
}

func TestUnreadableFileIsAFailure(t *testing.T) {
	skipAsRoot(t)
	f := newFixture(t)
	f.put("x", Frontmatter{"type": "Note"}, "")
	chmod(t, filepath.Join(f.notes, "x.md"), 0o000)
	if _, err := f.s.Get(f.ctx, f.r, "notes", "x"); err == nil || sentinel(err) {
		t.Fatalf("Get of an unreadable file = %v", err)
	} else {
		noHostPath(t, err, f.dir)
	}
	// A store that has not indexed it yet must read it.
	if _, err := newStore(t, Options{}).Search(f.ctx, f.r, "notes", "x", 0); err == nil || sentinel(err) {
		t.Fatalf("Search over an unreadable file = %v", err)
	}
	if _, err := f.s.Verify(f.ctx, f.r, "notes"); err == nil || sentinel(err) {
		t.Fatalf("Verify over an unreadable file = %v", err)
	}
	// A put replaces it whole.
	chmod(t, filepath.Join(f.notes, "x.md"), 0o200)
	f.put("x", Frontmatter{"type": "Note", "title": "t"}, "")
}

func TestUnwritableBundleLeavesNoTrace(t *testing.T) {
	skipAsRoot(t)
	f := newFixture(t)
	f.put("x", Frontmatter{"type": "Note"}, "old\n")
	chmod(t, f.notes, 0o500)
	if _, err := f.s.Put(f.ctx, f.r, "notes", "x", Frontmatter{"type": "Note"}, "new\n"); err == nil || sentinel(err) {
		t.Fatalf("Put into a read-only directory = %v", err)
	}
	if _, err := f.s.Put(f.ctx, f.r, "notes", "sub/y", Frontmatter{"type": "Note"}, ""); err == nil || sentinel(err) {
		t.Fatalf("Put needing a directory = %v", err)
	}
	if got := f.read("x.md"); got != "---\ntype: Note\n---\nold\n" {
		t.Fatalf("file = %q", got)
	}
	entries, err := os.ReadDir(f.notes)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %v", entries)
	}
}

func TestModes(t *testing.T) {
	dir := t.TempDir()
	s := newStore(t, Options{Modes: fsmode.Modes{Dir: 0o750, File: 0o640}})
	r := mapResolver{
		"own":    {Root: filepath.Join(dir, "own"), Writable: true, Create: true},
		"shared": {Root: filepath.Join(dir, "shared"), Writable: true, Create: true, Modes: fsmode.Modes{File: 0o644}},
	}
	ctx := context.Background()
	if _, err := s.Put(ctx, r, "own", "sub/a", Frontmatter{"type": "Note"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, r, "shared", "a", Frontmatter{"type": "Note"}, ""); err != nil {
		t.Fatal(err)
	}
	checks := map[string]fs.FileMode{
		"own": 0o750, "own/sub": 0o750, "own/sub/a.md": 0o640, "shared": 0o750, "shared/a.md": 0o644,
	}
	for rel, want := range checks {
		info, err := os.Stat(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", rel, got, want)
		}
	}
	// An update keeps the existing file's mode.
	if err := os.Chmod(filepath.Join(dir, "own", "sub", "a.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, r, "own", "sub/a", Frontmatter{"type": "Note", "title": "t"}, ""); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, "own", "sub", "a.md")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("update changed the mode: %v, %v", info, err)
	}
}

// TestRefusedPutCreatesNothing_UnwritableNewDirectory: a put that fails
// after it made directories removes them again.
func TestRefusedPutCreatesNothing_UnwritableNewDirectory(t *testing.T) {
	skipAsRoot(t)
	f := newFixture(t)
	okf := filepath.Join(f.dir, "okf")
	before := tree(t, f.dir)
	f.r["locked"] = Bundle{
		Root: filepath.Join(okf, "deep", "locked"), Confine: okf, Writable: true, Create: true,
		Modes: fsmode.Modes{Dir: 0o500},
	}
	if _, err := f.s.Put(f.ctx, f.r, "locked", "a", Frontmatter{"type": "Note"}, ""); err == nil {
		t.Fatal("Put into an unwritable new bundle succeeded")
	}
	if after := tree(t, f.dir); after != before {
		t.Fatalf("tree changed:\n%s\nwas\n%s", after, before)
	}
	f.put("x", Frontmatter{"type": "Note"}, "")
	before = tree(t, f.dir)
	f.r["notes"] = Bundle{Root: f.notes, Writable: true, Modes: fsmode.Modes{Dir: 0o500}}
	if _, err := f.s.Put(f.ctx, f.r, "notes", "a/b/c", Frontmatter{"type": "Note"}, ""); err == nil {
		t.Fatal("Put under an unwritable new directory succeeded")
	}
	if after := tree(t, f.dir); after != before {
		t.Fatalf("tree changed:\n%s\nwas\n%s", after, before)
	}
}

// TestUnusableBundleRoots_Locked is TestUnusableBundleRoots for roots in a
// directory whose mode denies writing.
func TestUnusableBundleRoots_Locked(t *testing.T) {
	skipAsRoot(t)
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	mkdir(t, locked)
	chmod(t, locked, 0o500)
	checkUnusableBundleRoots(t, dir, map[string]Bundle{
		"in a locked directory":       {Root: filepath.Join(locked, "x", "y")},
		"confined in a locked folder": {Root: filepath.Join(locked, "x"), Confine: locked},
	})
}
