//go:build !linux

package worker

import "os"

// HideFromChecks removes the run token from the environment commands
// inherit. On Linux it also hides it from /proc, see hide_linux.go; this is
// for running the worker on a laptop.
func HideFromChecks() error {
	return os.Unsetenv(TokenEnv)
}
