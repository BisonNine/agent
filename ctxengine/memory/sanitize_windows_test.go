//go:build windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package memory

import (
	"os"
	"testing"
)

func TestSanitizeSessionKey_Windows(t *testing.T) {
	tests := []struct {
		key  string
		want string
	}{
		{"alice", "alice"},
		{`telegram:1/2\3`, "telegram_1_2_3"},
		{`a<b>c"d|e?f*g`, "a_b_c_d_e_f_g"},
		{"a\x00b\x1fc\x7fd", "a_b_c\x7fd"},
		{"con", "_con"},
		{"CON", "_CON"},
		{"Nul.x", "_Nul.x"},
		{"aux .x", "_aux .x"},
		{"com1", "_com1"},
		{"LPT9", "_LPT9"},
		{"com¹", "_com¹"},
		{"lpt³.y", "_lpt³.y"},
		{"conout$", "_conout$"},
		{"com0", "com0"},
		{"com10", "com10"},
		{"console", "console"},
		{"x.con", "x.con"},
		{"bob\xff", "bob\xff"},
	}
	for _, tt := range tests {
		if got := SanitizeSessionKey(tt.key); got != tt.want {
			t.Errorf("SanitizeSessionKey(%q) = %q, want %q", tt.key, got, tt.want)
		}
	}
}

// A key naming a device or holding a forbidden character gets a file of its
// own that holds it.
func TestOpenSession_WindowsFileNames(t *testing.T) {
	for _, key := range []string{"con", "a|b", "nul.x"} {
		t.Run(key, func(t *testing.T) {
			dir := t.TempDir()
			writeSession(t, dir, key, "hello "+key)
			if _, err := os.Stat(ArchivePath(dir, key)); err != nil {
				t.Fatalf("archive file: %v", err)
			}
			keys, err := ListSessions(dir, nil)
			noErr(t, err)
			if len(keys) != 1 || keys[0] != key {
				t.Errorf("keys = %v, want [%s]", keys, key)
			}
		})
	}
}
