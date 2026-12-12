//go:build !windows

package cache

// isFileBusy reports whether err is a Windows sharing or lock violation. On
// POSIX systems deletion never fails because another process holds the file
// open, so this is always false.
func isFileBusy(error) bool { return false }
