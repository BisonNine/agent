/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package shell

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// shell imports only toolspec, fsmode, its own proc package,
// toolkit/untrusted (a standard-library-only leaf: the one way the SDK marks
// outside content for a model) and the standard library; never a host, spawnllm, ctxengine or cogmem. Test files
// are held to the same rule, and so is proc, except that it may use
// golang.org/x/sys.
func TestImportsRespectLayering(t *testing.T) {
	allowed := []string{
		"go.bison9.com/agent/fsmode",
		"go.bison9.com/agent/toolbox/shell",
		"go.bison9.com/agent/toolspec",
		"go.bison9.com/agent/toolkit/untrusted",
	}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range parsed.Imports {
			name, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			// A standard-library path has no dot in its first element.
			if first, _, _ := strings.Cut(name, "/"); !strings.Contains(first, ".") {
				continue
			}
			// proc alone may use x/sys, for Windows job objects (its own
			// guard lists it).
			ok := strings.HasPrefix(filepath.ToSlash(path), "proc/") && strings.HasPrefix(name, "golang.org/x/sys/")
			for _, a := range allowed {
				if name == a || strings.HasPrefix(name, a+"/") {
					ok = true
				}
			}
			if !ok {
				t.Errorf("%s imports %s", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
