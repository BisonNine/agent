//go:build unix

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package tlscert

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"go.bison9.com/agent/clock"
	"go.bison9.com/agent/fsmode"
)

// The umask is process-wide, so these tests do not run in parallel.
func TestGeneratedModesIgnoreUmask(t *testing.T) {
	stubHost(t, "alice", "", nil)
	for _, tc := range []struct {
		name            string
		umask           int
		modes           fsmode.Modes
		wantDir, wantFi fs.FileMode
	}{
		{"defaults under umask 000", 0o000, fsmode.Modes{}, 0o700, 0o600},
		{"defaults under umask 077", 0o077, fsmode.Modes{}, 0o700, 0o600},
		{"group-readable under umask 077", 0o077, fsmode.Modes{Dir: 0o750, File: 0o640}, 0o750, 0o640},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := syscall.Umask(tc.umask)
			defer syscall.Umask(old)
			dir := filepath.Join(t.TempDir(), "tls")
			c, err := Load(Options{Dir: dir, Missing: SelfSignedIfMissing, Modes: tc.modes, Clock: clock.NewFake(t0)})
			if err != nil {
				t.Fatal(err)
			}
			checkMode(t, dir, tc.wantDir)
			checkMode(t, filepath.Join(dir, DefaultCertName), tc.wantFi)
			checkMode(t, filepath.Join(dir, DefaultKeyName), tc.wantFi)
			if err := c.Regenerate(); err != nil {
				t.Fatal(err)
			}
			checkMode(t, filepath.Join(dir, DefaultCertName), tc.wantFi)
			checkMode(t, filepath.Join(dir, DefaultKeyName), tc.wantFi)
		})
	}
}

func checkMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != want {
		t.Errorf("%s mode = %o, want %o", filepath.Base(path), got, want)
	}
}
