//go:build windows

/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package kb

import (
	"errors"
	"syscall"
)

// symlinkPrivilegeMissing reports whether err is Windows refusing a symbolic
// link because the process may not create one.
func symlinkPrivilegeMissing(err error) bool {
	return errors.Is(err, syscall.ERROR_PRIVILEGE_NOT_HELD)
}
