/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package ctxengine

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// ctxengine sits above spawnllm and toolspec. It may import only its own
// packages, spawnllm, toolspec, fsmode, hook (for the one model-caller
// interface, hook.Caller, which its summaries take), toolkit/untrusted
// (a standard-library-only leaf: the one way the SDK marks outside content
// for a model), the standard library and SQLite; never cogmem, models or the loop. Test files are held to the
// same rule.
func TestImportsRespectLayering(t *testing.T) {
	allowed := []string{
		"go.bison9.com/agent/ctxengine",
		"go.bison9.com/agent/spawnllm",
		"go.bison9.com/agent/toolspec",
		"go.bison9.com/agent/fsmode",
		"go.bison9.com/agent/hook",
		"go.bison9.com/agent/toolkit/untrusted",
		"modernc.org/sqlite",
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
			ok := false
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
