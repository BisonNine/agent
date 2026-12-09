//go:build windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package memory

import "strings"

// sanitizeKeyForOS makes s, which has no ':' '/' or '\' left, a valid Windows
// file name: the characters Windows forbids in a file name (< > " | ? * and
// the control characters 0x00-0x1F) become '_', and a name that Windows
// would open as a device (CON, NUL, COM1, ...) is prefixed with '_'.
func sanitizeKeyForOS(s string) string {
	// Every character replaced is ASCII, so working on bytes leaves the rest
	// of the key, valid UTF-8 or not, as it is.
	b := []byte(s)
	for i, c := range b {
		if c < 0x20 || strings.IndexByte(`<>"|?*`, c) >= 0 {
			b[i] = '_'
		}
	}
	s = string(b)
	if isReservedDeviceName(s) {
		s = "_" + s
	}
	return s
}

// isReservedDeviceName reports whether Windows treats a file named name as a
// device: its part before the first '.', without trailing spaces, is a
// reserved device name, compared without regard to case.
func isReservedDeviceName(name string) bool {
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	for _, prefix := range []string{"COM", "LPT"} {
		if digit, ok := strings.CutPrefix(base, prefix); ok {
			switch digit {
			case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
				return true
			}
		}
	}
	return false
}
