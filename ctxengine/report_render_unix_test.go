//go:build unix

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package ctxengine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestCompactionRecorder_CaptureResetsMode resets the mode of an existing
// capture file when it appends to it.
func TestCompactionRecorder_CaptureResetsMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "compact.jsonl")
	rec := &compactionRecorder{sessionKey: "alice", debugPath: path, debugPerm: 0o600}
	rec.record("m1", "error", "bad JSON", time.Second, nil, "first")
	noErr(t, os.Chmod(path, 0o644))
	rec.record("m2", "ok", "", time.Second, nil, "second")

	info, err := os.Stat(path)
	noErr(t, err)
	if info.Mode().Perm() != 0o600 {
		t.Errorf("capture mode = %#o, want 0600", info.Mode().Perm())
	}
}
