//go:build !windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package memory

// sanitizeKeyForOS returns s unchanged: outside Windows, a key without ':'
// '/' and '\' is a valid file name.
func sanitizeKeyForOS(s string) string { return s }
