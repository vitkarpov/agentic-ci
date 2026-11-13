package worker

import (
	"fmt"
	"os"
	"syscall"
)

// HideFromChecks keeps the run token from the code under check. That code
// runs as our user, and a process can read the memory and the initial
// environment (/proc/<pid>/environ) of any other process of its user. The
// token there would let a test report "passed" for itself.
//
// Two things: the variable is removed from our environment, so commands we
// start don't inherit it (os/exec passes os.Environ()); and we become
// non-dumpable, which makes our /proc/<pid>/{environ,mem} root's and
// forbids ptrace by our user. Children get it reset on exec, they're
// ordinary processes; we aren't. Without CAP_SYS_PTRACE, dropped in the
// Pod, nothing of our user gets around it.
func HideFromChecks() error {
	if err := os.Unsetenv(TokenEnv); err != nil {
		return err
	}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0); errno != 0 {
		return fmt.Errorf("prctl(PR_SET_DUMPABLE, 0): %w", errno)
	}
	return nil
}
