//go:build unix

package coord

import (
	"errors"
	"syscall"
)

// processIsDefinitelyDead returns true for an invalid PID and when
// kill(pid, 0) returns ESRCH. Any other outcome (success, EPERM, other
// errno) is treated as "alive" — see IsStaleHolder for rationale.
// os.Process.Signal is no help here: on Linux it reports a dead process
// as os.ErrProcessDone.
func processIsDefinitelyDead(pid int) bool {
	if pid <= 0 {
		return true
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
