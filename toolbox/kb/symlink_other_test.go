//go:build !windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package kb

// symlinkPrivilegeMissing reports false: creating a symbolic link needs no
// privilege outside Windows.
func symlinkPrivilegeMissing(error) bool { return false }
