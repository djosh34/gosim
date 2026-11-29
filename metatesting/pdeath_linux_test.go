package metatesting

import (
	"os"
	"os/exec"
	"runtime"
	"sync"
	"testing"
	"time"
)

// threadsProgram set runs this test binary as the program of
// TestAChildOutlivesTheThreadThatStartedIt.
const threadsProgram = "METATESTING_THREADS_PROGRAM"

// The program's main goroutine keeps the main thread, which the runtime
// never ends, so that no goroutine forks a child from it.
func init() {
	if os.Getenv(threadsProgram) != "" {
		runtime.LockOSThread()
	}
}

// TestAChildOutlivesTheThreadThatStartedIt is #21's review: Linux sends
// Pdeathsig when the thread that forked the child ends, not the process
// (go.dev/issue/27505), and the runtime ends a thread whose goroutine
// exits while locked to it. A child forked from a pooled thread was
// killed while its parent ran, once a later goroutine locked that thread
// and exited. The test runs its binary as a program of its own, whose
// main thread forks nothing: it starts a child, then has rounds of
// goroutines lock their threads and exit, and the child must outlive
// them.
func TestAChildOutlivesTheThreadThatStartedIt(t *testing.T) {
	if os.Getenv(threadsProgram) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAChildOutlivesTheThreadThatStartedIt$", "-test.count=1", "-test.v")
		cmd.Env = append(os.Environ(), threadsProgram+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the program: %v\n%s", err, out)
		}
		return
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip(err)
	}
	cmd := exec.Command(sleep, "60")
	ended := make(chan struct{})
	if err := startChild(cmd, ended); err != nil {
		t.Fatal(err)
	}
	gone, waited := make(chan error, 1), make(chan struct{})
	go func() {
		gone <- cmd.Wait()
		close(waited)
	}()
	defer func() {
		_ = cmd.Process.Kill()
		<-waited
		close(ended)
	}()
	for round := range 50 {
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				runtime.LockOSThread() // never unlocked: the thread ends with this goroutine
				time.Sleep(time.Millisecond)
			})
		}
		wg.Wait()
		select {
		case err := <-gone:
			t.Fatalf("the child ended in round %d while its parent ran: %v", round, err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Logf("the child outlived 50 rounds of 8 threads ended")
}
