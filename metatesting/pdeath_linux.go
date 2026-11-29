package metatesting

import (
	"os/exec"
	"syscall"
)

// endWithParent has Linux kill the test binary cmd starts when the process
// that started it dies: one killed outright, as a timed-out `go test` is,
// runs no cleanup, and its child, spinning or stopped, held the prepared
// binary for good (djosh34/tigerstore#1013). SIGKILL ends a stopped one too.
func endWithParent(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
