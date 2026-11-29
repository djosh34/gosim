package metatesting

import (
	"os/exec"
	"runtime"
	"syscall"
)

// startChild starts the test binary cmd so that Linux kills it when its
// parent dies: one killed outright, as a timed-out `go test` is, runs no
// cleanup, and its child, spinning or stopped, held the prepared binary
// for good (djosh34/tigerstore#1013). SIGKILL ends a stopped one too.
// Linux sends Pdeathsig when the thread that forked the child ends, not
// the process, and the runtime ends a thread whose goroutine exits while
// locked to it: the child is started from a thread locked until ended
// closes, once the child is gone.
func startChild(cmd *exec.Cmd, ended <-chan struct{}) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	errc := make(chan error)
	go func() {
		runtime.LockOSThread() // never unlocked: the thread ends with this goroutine
		err := cmd.Start()
		errc <- err
		if err == nil {
			<-ended
		}
	}()
	return <-errc
}
