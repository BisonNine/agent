//go:build unix

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package tlscert

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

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

// A marked pair whose key cannot be read is an error, not a pair to
// regenerate: the key is left as it is.
func TestMarkedPairUnreadableKeyNotReplaced(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 000 file")
	}
	stubHost(t, "alice", "", nil)
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName)
	writeSelfSigned(t, certPath, keyPath, aliceNames, t0)
	before, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyPath, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(keyPath, 0o600) }) //nolint:errcheck // only lets TempDir clean up
	if _, err := Load(Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)}); err == nil {
		t.Error("Load succeeded with an unreadable key")
	}
	checkMode(t, keyPath, 0)
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(keyPath); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the key was rewritten: %v", err)
	}
}

// A marked pair near expiry whose key cannot be read is an error, not a pair
// to renew: the key is left as it is.
func TestExpiringMarkedPairUnreadableKeyNotReplaced(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 000 file")
	}
	stubHost(t, "alice", "", nil)
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName)
	writeSelfSigned(t, certPath, keyPath, aliceNames, t0)
	before := readBoth(t, dir)
	if err := os.Chmod(keyPath, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(keyPath, 0o600) }) //nolint:errcheck // only lets TempDir clean up
	clk := clock.NewFake(t0)
	opts := Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clk}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyPath, 0); err != nil {
		t.Fatal(err)
	}
	clk.Set(t0.AddDate(validityYears, 0, 0).Add(-10 * 24 * time.Hour))
	untouched := func(step string) {
		t.Helper()
		checkMode(t, keyPath, 0)
		if err := os.Chmod(keyPath, 0o600); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, readBoth(t, dir)) {
			t.Errorf("%s: the pair was rewritten", step)
		}
		if err := os.Chmod(keyPath, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Load(opts); err == nil {
		t.Error("Load succeeded with an unreadable key")
	}
	untouched("Load")
	if _, err := c.Reload(); err == nil {
		t.Error("Reload succeeded with an unreadable key")
	}
	untouched("Reload")
	if err := c.Regenerate(); err == nil {
		t.Error("Regenerate succeeded with an unreadable key")
	}
	untouched("Regenerate")
}

// The private key never gets the "other" permission bits, even when
// Modes.File grants them; the certificate keeps Modes.File.
func TestKeyNeverWorldReadable(t *testing.T) {
	stubHost(t, "alice", "", nil)
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	dir := filepath.Join(t.TempDir(), "tls")
	c, err := Load(Options{Dir: dir, Missing: SelfSignedIfMissing, Modes: fsmode.Modes{File: 0o644}, Clock: clock.NewFake(t0)})
	if err != nil {
		t.Fatal(err)
	}
	checkMode(t, filepath.Join(dir, DefaultCertName), 0o644)
	checkMode(t, filepath.Join(dir, DefaultKeyName), 0o640)
	if err := c.Regenerate(); err != nil {
		t.Fatal(err)
	}
	checkMode(t, filepath.Join(dir, DefaultCertName), 0o644)
	checkMode(t, filepath.Join(dir, DefaultKeyName), 0o640)
}

// Missing parents of Dir are created with Modes.Dir exactly, whatever the
// umask; an existing ancestor is left as it is.
func TestMissingParentsGetDirMode(t *testing.T) {
	stubHost(t, "alice", "", nil)
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	base := t.TempDir()
	if err := os.Chmod(base, 0o711); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "app", "tls")
	if _, err := Load(Options{Dir: dir, Missing: SelfSignedIfMissing, Modes: fsmode.Modes{Dir: 0o750, File: 0o640}, Clock: clock.NewFake(t0)}); err != nil {
		t.Fatal(err)
	}
	checkMode(t, base, 0o711)
	checkMode(t, filepath.Join(base, "app"), 0o750)
	checkMode(t, dir, 0o750)
	checkMode(t, filepath.Join(dir, DefaultKeyName), 0o640)
}
