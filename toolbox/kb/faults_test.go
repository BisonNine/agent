/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package kb

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// sentinel reports whether err matches one of the errors a caller acts on.
func sentinel(err error) bool {
	for _, s := range []error{ErrUnknownKB, ErrNotFound, ErrReadOnly, ErrInvalid, ErrTooLarge} {
		if errors.Is(err, s) {
			return true
		}
	}
	return false
}

// TestUnusableBundleRoots: a root that cannot be opened or created is an
// unknown knowledge base named as the caller asked, whose error holds no
// host path (it is logged instead), and a put leaves nothing behind.
func TestUnusableBundleRoots(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "file"), "x")
	locked := filepath.Join(dir, "locked")
	mkdir(t, locked)
	checkUnusableBundleRoots(t, dir, map[string]Bundle{
		"under a file":                  {Root: filepath.Join(dir, "file", "x", "y")},
		"confined under a file":         {Root: filepath.Join(dir, "file", "x"), Confine: dir},
		"confine is a file, no create":  {Root: filepath.Join(dir, "file", "x"), Confine: filepath.Join(dir, "file")},
		"root is a file, no create":     {Root: filepath.Join(dir, "file"), Confine: dir},
		"root is a file, unconfined":    {Root: filepath.Join(dir, "file")},
		"relative root":                 {Root: "relative"},
		"relative confine":              {Root: dir, Confine: "relative"},
		"root outside confine":          {Root: dir, Confine: locked},
		"confine is a file, and create": {Root: filepath.Join(dir, "file", "x"), Confine: filepath.Join(dir, "file")},
	})
}

// TestUnusableBundleRoots_Linked is TestUnusableBundleRoots for roots reached
// through symbolic links.
func TestUnusableBundleRoots_Linked(t *testing.T) {
	dir := t.TempDir()
	mkdir(t, filepath.Join(dir, "okf", "bob", "notes"))
	symlinkOrSkip(t, filepath.Join("..", "bob", "notes"), filepath.Join(dir, "okf", "alice"))
	mkdir(t, filepath.Join(dir, "okf", "carol"))
	symlinkOrSkip(t, filepath.Join("..", "bob", "notes"), filepath.Join(dir, "okf", "carol", "notes"))
	okf := filepath.Join(dir, "okf")
	checkUnusableBundleRoots(t, dir, map[string]Bundle{
		"linked to a sibling":            {Root: filepath.Join(okf, "alice"), Confine: okf},
		"linked to a sibling, no create": {Root: filepath.Join(okf, "alice"), Confine: okf},
		"under a linked parent":          {Root: filepath.Join(okf, "alice", "x"), Confine: okf},
		"linked root below":              {Root: filepath.Join(okf, "carol", "notes"), Confine: okf},
	})
}

// symlinkOrSkip creates newname as a symbolic link to oldname, and skips the
// test when the process lacks the privilege to create one (Windows without
// Developer Mode or administrator rights).
func symlinkOrSkip(t *testing.T, oldname, newname string) {
	t.Helper()
	err := os.Symlink(oldname, newname)
	if symlinkPrivilegeMissing(err) {
		t.Skipf("cannot create a symbolic link: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// checkUnusableBundleRoots checks each bundle, whose root is under dir, is
// unusable as TestUnusableBundleRoots describes.
func checkUnusableBundleRoots(t *testing.T, dir string, bundles map[string]Bundle) {
	t.Helper()
	var logs strings.Builder
	s := newStore(t, Options{Logger: slog.New(slog.NewTextHandler(&lockedWriter{w: &logs}, nil))})
	for name, b := range bundles {
		t.Run(name, func(t *testing.T) {
			b.Writable = true
			b.Create = !strings.Contains(name, "no create")
			r := mapResolver{"b": b}
			before := tree(t, dir)
			_, err := s.Put(context.Background(), r, "b", "sub/a", Frontmatter{"type": "Note"}, "")
			if !errors.Is(err, ErrUnknownKB) || !strings.Contains(err.Error(), `"b"`) {
				t.Fatalf("Put = %v, want an unusable bundle", err)
			}
			noHostPath(t, err, dir)
			if after := tree(t, dir); after != before {
				t.Fatalf("a refused put changed the tree:\n%s\nwas\n%s", after, before)
			}
			ops := map[string]func() error{
				"get":    func() error { _, err := s.Get(context.Background(), r, "b", "a"); return err },
				"search": func() error { _, err := s.Search(context.Background(), r, "b", "a", 0); return err },
				"verify": func() error { _, err := s.Verify(context.Background(), r, "b"); return err },
			}
			for op, run := range ops {
				err := run()
				if !b.Create && !errors.Is(err, ErrUnknownKB) {
					t.Errorf("%s = %v, want an unusable bundle", op, err)
				}
				noHostPath(t, err, dir)
			}
		})
	}
	if !strings.Contains(logs.String(), dir) {
		t.Fatalf("the detail was not logged: %s", logs.String())
	}
}

// tree lists the entries under dir, for comparing before and after.
func tree(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // an unreadable directory is listed as it is
		}
		b.WriteString(p + "\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestIndexFailures(t *testing.T) {
	f := newFixture(t)
	f.put("a", Frontmatter{"type": "Note"}, "alpha\n")
	if _, err := f.s.Search(f.ctx, f.r, "notes", "alpha", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.index.db.Exec(`ALTER TABLE sections RENAME TO parked`); err != nil {
		t.Fatal(err)
	}
	// A write stands when the index cannot follow it; the next search
	// reads the file again.
	f.put("a", Frontmatter{"type": "Note"}, "beta\n")
	f.put("b", Frontmatter{"type": "Note"}, "beta\n")
	if _, err := f.s.Search(f.ctx, f.r, "notes", "beta", 0); err == nil || sentinel(err) {
		t.Fatalf("Search without its table = %v", err)
	}
	if err := os.Remove(filepath.Join(f.notes, "a.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Search(f.ctx, f.r, "notes", "beta", 0); err == nil {
		t.Fatal("Search dropped a row without its table")
	}
	if _, err := f.s.index.db.Exec(`ALTER TABLE parked RENAME TO sections`); err != nil {
		t.Fatal(err)
	}
	hits, err := f.s.Search(f.ctx, f.r, "notes", "beta", 0)
	if err != nil || len(hits) != 1 || hits[0].ID != "b" {
		t.Fatalf("Search after the index recovered = %+v, %v", hits, err)
	}
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Search(f.ctx, f.r, "notes", "beta", 0); err == nil || sentinel(err) {
		t.Fatalf("Search after Close = %v", err)
	}
}

func TestOddValues(t *testing.T) {
	for _, in := range []string{"x: !!bool maybe", "x: !!int many", "x: !!float much"} {
		if _, problems := parseConcept([]byte("---\ntype: a\n" + in + "\n---\n")); !hasField(problems, "frontmatter.x") {
			t.Errorf("%s: problems = %+v", in, problems)
		}
	}
	if _, ok := jsonNumber(json.Number("1e999")); ok {
		t.Error("jsonNumber accepted an out-of-range number")
	}
	_, err := canonicalize(Frontmatter{"type": "a", "deep": []any{map[string]any{"n": json.Number("1e400")}}})
	if !hasField(fieldsOf(t, err), "frontmatter.deep[0].n") {
		t.Errorf("an out-of-range number was accepted: %v", err)
	}
	if got := canonicalJSON(map[string]any{"f": func() {}}); !strings.HasPrefix(got, "\x00") {
		t.Errorf("canonicalJSON of a func = %q", got)
	}
	// A value that is not JSON-shaped cannot read back the same.
	if _, renderErr := renderFrontmatter(Frontmatter{"type": "a", "x": struct{}{}}, nil); renderErr == nil {
		t.Error("renderFrontmatter accepted a value that does not read back")
	}
	text, err := renderFrontmatter(Frontmatter{"type": "a", "x": " lead\nnext", "y": "tab\tand\nline", "l": []any{"a\nb", "c"}}, nil)
	if err != nil || !strings.Contains(text, `x: " lead\nnext"`) || !strings.Contains(text, `y: "tab\tand\nline"`) {
		t.Errorf("render = %q, %v", text, err)
	}
	if n := stringNode("a\nb", true); n.Style != yaml.DoubleQuotedStyle {
		t.Errorf("safe multi-line style = %v", n.Style)
	}
	e := invalid("kb", "id", FieldError{Field: "a", Reason: "is bad"}, FieldError{Field: "b", Reason: "is worse"})
	if got := e.Error(); got != `invalid concept "id" in "kb": a is bad; b is worse` {
		t.Errorf("Error = %q", got)
	}
	if got := (&ValidationError{}).Error(); got != "invalid concept" {
		t.Errorf("Error = %q", got)
	}
}

func TestResolverFailureOnEveryOperation(t *testing.T) {
	s := newStore(t, Options{})
	r := errResolver{errors.New("boom")}
	ctx := context.Background()
	if _, err := s.Put(ctx, r, "x", "a", Frontmatter{"type": "a"}, ""); err == nil || sentinel(err) {
		t.Errorf("Put = %v", err)
	}
	if _, err := s.Search(ctx, r, "x", "a", 0); err == nil || sentinel(err) {
		t.Errorf("Search = %v", err)
	}
	if _, err := s.Verify(ctx, r, "x"); err == nil || sentinel(err) {
		t.Errorf("Verify = %v", err)
	}
}
