//go:build !sim

package behavior_test

import (
	"bytes"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jellevandenhooff/gosim/metatesting"
)

func TestWriteArtifact(t *testing.T) {
	mt := metatesting.ForCurrentPackage(t)
	run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestWriteArtifact", Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if run.Failed || string(run.Artifacts["artifact.txt"]) != "hello" {
		t.Errorf("got failed %v, artifacts %q", run.Failed, run.Artifacts)
	}
}

// TestOutputChangesNothing runs TestOutput with no output, with an output
// that is there already (which it cuts), with a new one and one it leaves
// open, and with an output it does not make: all draw the same values and
// end with the same checksum, and the host's files hold what the runs
// wrote. TestOutputSkipped, which never calls CreateOutput, draws the
// same values too, so no call took a draw, not even the first. An output
// whose file the host cannot make fails with the host's error.
func TestOutputChangesNothing(t *testing.T) {
	dir := t.TempDir()
	there, fresh, open, other := filepath.Join(dir, "there"), filepath.Join(dir, "fresh"), filepath.Join(dir, "open"), filepath.Join(dir, "other")
	// A file there already is cut, not written over in part.
	if err := os.WriteFile(there, []byte("an older and longer content than the run's"), 0o600); err != nil {
		t.Fatal(err)
	}
	mt := metatesting.ForCurrentPackage(t)
	var runs []*metatesting.RunResult
	outs := []map[string]string{nil, {"out": there}, {"out": fresh, "open": open}, {"unused": other}}
	for _, out := range outs {
		run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestOutput", Seed: 3, Outputs: out})
		if err != nil {
			t.Fatal(err)
		}
		if run.Failed {
			t.Fatalf("outputs %v: the run failed: %s", out, run.Err)
		}
		runs = append(runs, run)
	}
	skipped, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestOutputSkipped", Seed: 3})
	if err != nil || skipped.Failed {
		t.Fatalf("TestOutputSkipped: %v, %+v", err, skipped)
	}
	for _, c := range []struct {
		path, want string
		run        int
	}{{there, "to the host 42", 1}, {fresh, "to the host 42", 2}, {open, "left open", -1}} {
		b, err := os.ReadFile(c.path)
		if err != nil || string(b) != c.want {
			t.Errorf("%s holds %q (%v), want %q", c.path, b, err, c.want)
		}
		if c.run >= 0 && string(runs[c.run].Artifacts["back"]) != c.want {
			t.Errorf("run %d read back %q", c.run, runs[c.run].Artifacts["back"])
		}
	}
	for _, path := range []string{fresh, open} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("a new output %s: %v, %v; want mode 0600", path, info, err)
		}
	}
	for _, i := range []int{0, 3} {
		if b, ok := runs[i].Artifacts["back"]; ok {
			t.Errorf("run %d, given no output out, read back %q", i, b)
		}
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Errorf("an output the run did not make is on the host: %v", err)
	}
	for i, run := range runs[1:] {
		if !bytes.Equal(run.Checksum, runs[0].Checksum) || string(run.Artifacts["draws"]) != string(runs[0].Artifacts["draws"]) {
			t.Errorf("run %d: checksum %x, draws %q; without an output %x, %q", i+1, run.Checksum, run.Artifacts["draws"], runs[0].Checksum, runs[0].Artifacts["draws"])
		}
	}
	// Another test's checksum differs anyway; its draws come from the
	// same stream, which a draw before them would move.
	if string(skipped.Artifacts["draws"]) != string(runs[0].Artifacts["draws"]) {
		t.Errorf("TestOutputSkipped drew %q; TestOutput with no output %q", skipped.Artifacts["draws"], runs[0].Artifacts["draws"])
	}
	// An output whose file the host cannot make, in a directory that is
	// not there or at a directory, fails with the host's error, not as an
	// output the run was not given.
	for path, want := range map[string]string{filepath.Join(dir, "gone", "out"): "no such file or directory", dir: "is a directory"} {
		run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestOutput", Seed: 3, Outputs: map[string]string{"out": path}})
		if err != nil {
			t.Fatal(err)
		}
		if !run.Failed || !strings.Contains(string(run.LogOutput), want) {
			t.Errorf("a run given the output %s: failed %v, log %q, want %q", path, run.Failed, run.LogOutput, want)
		}
	}
}

// TestInputChangesNothing runs TestInput with an input and without: the
// run with it reads the input's bytes, and both draw the same values and
// end with the same checksum. A run given an input the test does not open
// plays out the same too.
func TestInputChangesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(path, []byte("from the host"), 0o600); err != nil {
		t.Fatal(err)
	}
	mt := metatesting.ForCurrentPackage(t)
	var runs []*metatesting.RunResult
	for _, in := range []map[string]string{nil, {"data": path}, {"other": path}} {
		run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestInput", Seed: 3, Inputs: in})
		if err != nil {
			t.Fatal(err)
		}
		if run.Failed {
			t.Fatalf("inputs %v: the run failed: %s", in, run.Err)
		}
		runs = append(runs, run)
	}
	if got := string(runs[1].Artifacts["input"]); got != "13 from the host" {
		t.Errorf("the run read %q from its input", got)
	}
	for _, i := range []int{0, 2} {
		if b, ok := runs[i].Artifacts["input"]; ok {
			t.Errorf("run %d, given no input data, read %q", i, b)
		}
	}
	// An input whose file the host cannot open fails the open with the
	// host's error, not as an input the run was not given.
	run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestInput", Seed: 3, Inputs: map[string]string{"data": filepath.Join(t.TempDir(), "gone")}})
	if err != nil {
		t.Fatal(err)
	}
	if !run.Failed || !strings.Contains(string(run.LogOutput), "no such file or directory") {
		t.Errorf("a run given an input whose file is gone: failed %v, log %q", run.Failed, run.LogOutput)
	}
	for i, run := range runs[1:] {
		if !bytes.Equal(run.Checksum, runs[0].Checksum) || string(run.Artifacts["draws"]) != string(runs[0].Artifacts["draws"]) {
			t.Errorf("run %d: checksum %x, draws %q; without an input %x, %q", i+1, run.Checksum, run.Artifacts["draws"], runs[0].Checksum, runs[0].Artifacts["draws"])
		}
	}
}

func TestWallLimit(t *testing.T) {
	mt := metatesting.ForCurrentPackage(t)
	run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestWallLimit", Seed: 1, ExtraEnv: []string{"TESTINGWALL=1"}, WallLimit: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if run.Failed || !strings.Contains(string(run.Artifacts["stacks"]), "TestWallLimit") {
		t.Errorf("got failed %v, stacks %q", run.Failed, run.Artifacts["stacks"])
	}
	// The limit ends with its run.
	run, err = mt.RunQuiet(&metatesting.RunConfig{Test: "TestWriteArtifact", Seed: 1})
	if err != nil || run.Failed {
		t.Errorf("the next run: %v, failed %v", err, run != nil && run.Failed)
	}
}

func TestWallKill(t *testing.T) {
	mt := metatesting.ForCurrentPackage(t)
	run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestWallKill", Seed: 1, ExtraEnv: []string{"TESTINGWALL=1"}, WallKill: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if !run.Failed || !run.Ended || string(run.Artifacts["before.txt"]) != "saved" || !strings.Contains(string(run.Artifacts["gosim-stacks.txt"]), "TestWallKill") || !strings.Contains(run.Err, "TestWallKill with seed 1") {
		t.Errorf("got failed %v, ended %v, err %q, artifacts %q", run.Failed, run.Ended, run.Err, slices.Sorted(maps.Keys(run.Artifacts)))
	}
	// The next run starts a new test binary.
	run, err = metatesting.ForCurrentPackage(t).RunQuiet(&metatesting.RunConfig{Test: "TestWriteArtifact", Seed: 1})
	if err != nil || run.Failed || string(run.Artifacts["artifact.txt"]) != "hello" {
		t.Errorf("the next run: %v, %+v", err, run)
	}
}

func TestUnimplementedHook(t *testing.T) {
	mt := metatesting.ForCurrentPackage(t)
	run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestUnimplementedHook", Seed: 1, ExtraEnv: []string{"TESTINGFAIL=1"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "unimplemented hook: reflect.MapOf"; !run.Failed || run.Err != want {
		t.Errorf("got failed %v, err %q; want err %q", run.Failed, run.Err, want)
	}
}

func TestFatalUnlock(t *testing.T) {
	mt := metatesting.ForCurrentPackage(t)
	run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestFatalUnlock", Seed: 1, ExtraEnv: []string{"TESTINGFAIL=1"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "fatal error: sync: unlock of unlocked mutex"; !run.Failed || run.Err != want {
		t.Errorf("got failed %v, err %q; want err %q", run.Failed, run.Err, want)
	}
}

func TestEmbedBytesPerRun(t *testing.T) {
	mt := metatesting.ForCurrentPackage(t)
	for range 2 {
		run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestEmbedBytesPerRun", Seed: 1})
		if err != nil {
			t.Fatal(err)
		}
		if run.Failed {
			t.Errorf("a run failed: %s", run.LogOutput)
		}
	}
}

func TestMaphashComparable(t *testing.T) {
	mt := metatesting.ForCurrentPackage(t)
	run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestMaphashComparable", Seed: 1, ExtraEnv: []string{"TESTINGFAIL=1"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "unimplemented hook: hash/maphash.comparableHashUnimplemented"; !run.Failed || run.Err != want {
		t.Errorf("got failed %v, err %q; want err %q\n%s", run.Failed, run.Err, want, run.LogOutput)
	}
}

// procStat returns the fields of /proc/<pid>/stat after the command, which
// is in parentheses: the state, the parent's pid, and so on.
func procStat(pid int) []string {
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return nil
	}
	return strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
}

// procCPU returns the CPU time the process pid used so far.
func procCPU(t *testing.T, pid int) time.Duration {
	f := procStat(pid)
	if len(f) < 13 {
		t.Fatalf("no process %d", pid)
	}
	// utime and stime, in clock ticks of 1/100 s.
	utime, _ := strconv.ParseInt(f[11], 10, 64)
	stime, _ := strconv.ParseInt(f[12], 10, 64)
	return time.Duration(utime+stime) * 10 * time.Millisecond
}

// spinningChild waits for a child of this process that is a metatest
// binary and has used 500 ms of CPU time since the wait began: the one
// whose run spins, not an idle binary another test left. It fails the test
// if done closes first.
func spinningChild(t *testing.T, parent int, done <-chan struct{}) int {
	self := strconv.Itoa(parent)
	start := make(map[int]time.Duration)
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		select {
		case <-done:
			t.Fatal("the run ended before its process was stopped")
		default:
		}
		procs, err := os.ReadDir("/proc")
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range procs {
			pid, err := strconv.Atoi(p.Name())
			if err != nil {
				continue
			}
			f := procStat(pid)
			if len(f) < 2 || f[0] == "Z" || f[1] != self {
				continue
			}
			if cmd, err := os.ReadFile(filepath.Join("/proc", p.Name(), "cmdline")); err != nil || !bytes.Contains(cmd, []byte("-metatest")) {
				continue
			}
			cpu := procCPU(t, pid)
			if s, ok := start[pid]; !ok {
				start[pid] = cpu
			} else if cpu-s >= 500*time.Millisecond {
				return pid
			}
		}
	}
	t.Fatal("no metatest binary under this process spins")
	return 0
}

// TestAChildEndsWithItsParent is djosh34/tigerstore#1013: a test binary
// that metatesting started outlived a parent killed outright, as a
// timed-out `go test` is, which runs no cleanup. One that spins never
// ends, and one that is stopped (TestCPUKillStarved) stays stopped, and
// either holds the prepared binary. This test runs itself as a parent
// whose run spins, kills that parent, and checks that the child ends.
func TestAChildEndsWithItsParent(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("finds the child through /proc")
	}
	if os.Getenv("TESTINGPARENT") == "1" {
		// The parent: its run spins until a limit of an hour.
		_, _ = metatesting.ForCurrentPackage(t).RunQuiet(&metatesting.RunConfig{Test: "TestWallKill", Seed: 1, ExtraEnv: []string{"TESTINGWALL=1"}, WallKill: time.Hour})
		return
	}
	// The prepared binary is built, or found, before the parent looks
	// for it; what the parent says goes to the test's output.
	metatesting.ForCurrentPackage(t)
	parent := exec.Command(os.Args[0], "-test.run=^TestAChildEndsWithItsParent$")
	parent.Env = append(os.Environ(), "TESTINGPARENT=1")
	parent.Stderr = os.Stderr
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() {
		_ = parent.Wait()
		close(waited)
	}()
	// On a failure below, the parent and its spinning child do not run
	// on until their limit of an hour.
	t.Cleanup(func() {
		_ = parent.Process.Kill()
		<-waited
	})
	child := spinningChild(t, parent.Process.Pid, waited)
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-waited
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if f := procStat(child); len(f) == 0 || f[0] == "Z" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child %d still runs 10 s after its parent was killed: %v", child, procStat(child))
		}
	}
}

// TestAChildOutlivesTheThreadThatStartedIt is #21's review: Linux sends
// the parent's death signal when the thread that forked the child ends,
// and the runtime ends a thread whose goroutine exits while locked to it.
// Started from a thread the runtime pooled, the child was killed while its
// parent ran, once a later goroutine locked that thread and exited. Many
// goroutines here lock their threads and exit; the child still answers.
func TestAChildOutlivesTheThreadThatStartedIt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the death signal is Linux's")
	}
	mt := metatesting.ForCurrentPackage(t)
	if run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestWriteArtifact", Seed: 1}); err != nil || run.Failed {
		t.Fatalf("the first run: %v, %+v", err, run)
	}
	for range 50 {
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				runtime.LockOSThread() // never unlocked: the thread ends
				time.Sleep(time.Millisecond)
			})
		}
		wg.Wait()
	}
	run, err := mt.RunQuiet(&metatesting.RunConfig{Test: "TestWriteArtifact", Seed: 1})
	if err != nil || run.Failed || run.Ended {
		t.Fatalf("a run after threads that locked and ended: %v, %+v", err, run)
	}
}
