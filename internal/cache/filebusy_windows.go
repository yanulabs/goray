//go:build windows

package cache

import (
	"errors"
	"syscall"
)

// Windows error codes for sharing and lock violations. The syscall package
// does not export them; deleting a SQLite database still open by another
// process returns ERROR_SHARING_VIOLATION.
const (
	errorSharingViolation syscall.Errno = 32
	errorLockViolation    syscall.Errno = 33
)

// isFileBusy reports whether err is a Windows sharing or lock violation.
func isFileBusy(err error) bool {
	return errors.Is(err, errorSharingViolation) ||
		errors.Is(err, errorLockViolation)
}
