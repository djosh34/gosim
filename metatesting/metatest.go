package metatesting

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/jellevandenhooff/gosim/gosimruntime"
	"github.com/jellevandenhooff/gosim/internal/gosimtool"
	"github.com/jellevandenhooff/gosim/internal/prettylog"
)

// The structs below are copied from gosimruntime.runConfig and
// gosimruntime.runResult. Keep in sync.
// They are copied to give a nice documentation view without refering to
// internal types.

// A RunConfig configures a test invocation.
type RunConfig struct {
	Test     string
	Seed     int64
	ExtraEnv []string
	Simtrace string
	// WallLimit, if set, is the run's limit of real time, which the
	// simulation reads with gosim.WallLimitPassed. WallKill, if set,
	// ends the test binary after that much real time, for a run that never
	// gets to read WallLimit: the run fails with what it saved and logged
	// so far, every goroutine's stack in the artifact gosim-stacks.txt,
	// and Ended set, and the next run starts a new test binary.
	WallLimit time.Duration
	WallKill  time.Duration
	// CPUKill, if set, ends the test binary in the same way once the
	// process has used that much CPU time in the run, or its CPU time cannot
	// be read. A run that spins passes it; a run whose process is starved
	// of CPU does not, so that only WallKill ends it. The limit is checked
	// once a second, and once more when the run ends: a run found past it,
	// or whose CPU time cannot be read, only then fails with what it saved
	// and logged, without stacks, and the binary goes on.
	CPUKill time.Duration
}

// A RunResult contains the result fo a test run.
type RunResult struct {
	Seed      int64
	Checksum  []byte
	Failed    bool
	LogOutput []byte
	Err       string // TODO: reconsider this type?
	// Artifacts holds the data the run passed to gosim.WriteArtifact, by name.
	Artifacts map[string][]byte
	// Ended is set when the test binary ended after this result, as after
	// RunConfig.WallKill or CPUKill; the next run starts a new one.
	Ended bool
}

// A MetaT runs gosim tests for a given package. It can run tests with various
// flags and returns their results.
//
// Behind the scenes a MetaT executes and controls a gosim test binary.
type MetaT struct {
	cmd *exec.Cmd

	w *json.Encoder
	r *json.Decoder
	// marks gets a value each time the forwarded stderr reaches a result
	// mark: the first error of forwarding so far, or nil. It is closed
	// when stderr ends.
	marks chan error

	// key is the MetaT's key in runnerMap, and dead the error that ended
	// its test binary, after which ForOtherPackage starts a new one.
	key  string
	dead error
	// ended is closed once the test binary ended (startChild).
	ended chan struct{}
}

var (
	errEnded    = errors.New("the test binary ended after its run passed RunConfig.WallKill")
	errEndedCPU = errors.New("the test binary ended after its run passed RunConfig.CPUKill, or its CPU time could not be read")
)

// fail ends the MetaT's test binary after err, and keeps ForOtherPackage
// from handing out the MetaT again.
func (r *MetaT) fail(err error) error {
	// The binary may have ended already, and then Kill fails with
	// os.ErrProcessDone; Wait reports how it ended either way.
	if kerr := r.cmd.Process.Kill(); kerr != nil && !errors.Is(kerr, os.ErrProcessDone) {
		err = errors.Join(err, kerr)
	}
	// Wait closes the stderr pipe, so the binary's last words, such as a
	// panic, are forwarded first: the forwarder closes marks at the end.
	var ferr error
	for e := range r.marks {
		if ferr == nil {
			ferr = e
		}
	}
	r.dead = fmt.Errorf("the test binary ended: %w", errors.Join(err, ferr, r.cmd.Wait()))
	// fail may run again, as on a run's error and then a test's cleanup.
	select {
	case <-r.ended:
	default:
		close(r.ended)
	}
	runnerMapMu.Lock()
	if runnerMap[r.key] == r {
		delete(runnerMap, r.key)
	}
	runnerMapMu.Unlock()
	return r.dead
}

// forward is where a MetaT's test binary's stderr goes, each line
// prefixed: os.Stderr, or what a test sets.
var forward io.Writer = os.Stderr

// forwardStderr copies the lines of the test binary's stderr to forward,
// each prefixed, and sends on marks for each result mark it reads, with
// the first error of forward so far. At the end of stderr it sends that
// error, or one of reading stderr, if there is one, and closes marks.
// After an error it forwards nothing more.
func forwardStderr(stderr io.Reader, marks chan<- error) {
	defer close(marks)
	var failed error
	r := bufio.NewReader(stderr)
	for {
		line, err := r.ReadString('\n')
		// The mark ends its line, after whatever the run wrote without a
		// newline.
		text, mark := strings.CutSuffix(strings.TrimSuffix(line, "\n"), gosimruntime.MetatestResultMark)
		if !mark {
			text = line
		}
		if text != "" && failed == nil {
			if !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			if _, werr := io.WriteString(forward, "metatest binary: "+text); werr != nil {
				failed = fmt.Errorf("forwarding the test binary's stderr: %w", werr)
			}
		}
		if mark {
			marks <- failed
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && failed == nil {
				failed = fmt.Errorf("reading the test binary's stderr: %w", err)
			}
			if failed != nil {
				// The error once more, for a write error that no mark
				// carried, or a read error.
				marks <- failed
			}
			return
		}
	}
}

func newRunner(path string) (*MetaT, error) {
	cmd := exec.Command(path, "-metatest")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}

	ended := make(chan struct{})
	if err := startChild(cmd, ended); err != nil {
		return nil, err
	}
	marks := make(chan error, 1)
	go forwardStderr(stderr, marks)

	w := json.NewEncoder(stdin)
	r := json.NewDecoder(stdout)

	return &MetaT{
		cmd: cmd,

		w:     w,
		r:     r,
		marks: marks,
		ended: ended,
	}, nil
}

// waitStderr waits until the test binary's stderr up to the mark of the
// result just read is forwarded, or stderr ended, and returns an error of
// the forwarding.
func (r *MetaT) waitStderr() error {
	return <-r.marks
}

// TODO: Support match expressions?
func (r *MetaT) ListTests() ([]string, error) {
	if err := r.w.Encode(&RunConfig{
		Test: "listtests",
	}); err != nil {
		return nil, err
	}

	var tests []string
	if err := r.r.Decode(&tests); err != nil {
		return nil, err
	}
	if err := r.waitStderr(); err != nil {
		return nil, err
	}

	return tests, nil
}

/*
func (r *Runner) Close() {
	r.cmd.Process.Kill()
	r.cmd.Wait()
}
*/

func (r *MetaT) RunAllTests(t *testing.T) {
	// TODO: Parallel tests for multiple seeds/tests?

	tests, err := r.ListTests()
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range tests {
		t.Run(test, func(t *testing.T) {
			run, err := r.Run(t, &RunConfig{
				Test: test,
				Seed: 1,
			})
			if err != nil {
				t.Fatal(err)
			}
			if run.Failed {
				t.Error("failed")
			}
		})
	}
}

func (r *MetaT) Run(t *testing.T, config *RunConfig) (*RunResult, error) {
	t.Helper()

	result, err := r.RunQuiet(config)
	if err != nil {
		return nil, err
	}

	b := new(bytes.Buffer)

	// TODO: include "gosim test ..." line?
	fmt.Fprintf(b, "\n> running %s [seed=%d]\n", config.Test, config.Seed)

	w := prettylog.NewWriter(b)

	out := result.LogOutput
	for len(out) > 0 {
		idx := bytes.IndexByte(out, '\n')
		if idx == -1 {
			idx = len(out) - 1
		}
		line := out[:idx+1]
		out = out[idx+1:]
		w.Write([]byte(line))
	}
	t.Log(b.String())

	return result, nil
}

// RunQuiet runs a test like Run, without logging its output.
func (r *MetaT) RunQuiet(config *RunConfig) (*RunResult, error) {
	// TODO: Handle concurrent runs (lock?)

	if r.dead != nil {
		return nil, r.dead
	}
	if err := r.w.Encode(config); err != nil {
		return nil, r.fail(err)
	}

	var result RunResult
	if err := r.r.Decode(&result); err != nil {
		// TODO: Print results that fail to decode
		return nil, r.fail(err)
	}
	if err := r.waitStderr(); err != nil {
		return nil, r.fail(err)
	}
	if result.Ended {
		// The runtime's error names the limit the run passed, or says that
		// its CPU time could not be read.
		if strings.Contains(result.Err, "CPU time") {
			r.fail(fmt.Errorf("%w: %s", errEndedCPU, result.Err))
		} else {
			r.fail(errEnded)
		}
	}
	return &result, nil
}

var (
	runnerMapMu sync.Mutex
	runnerMap   = make(map[string]*MetaT)
)

// ForOtherPackage returns a *MetaT for the specified package, translated with
// the given extra build tags (gosim build-tests -tags).
func ForOtherPackage(t *testing.T, pkg string, tags ...string) *MetaT {
	if gosimruntime.IsSim() {
		t.Fatalf("metatest cannot be used from within gosim")
	}

	runnerMapMu.Lock()
	defer runnerMapMu.Unlock()

	key := strings.Join(append([]string{pkg}, tags...), " ")
	runner, ok := runnerMap[key]
	if ok {
		return runner
	}

	path := gosimtool.GetPathForPrecompiledTestBinary(t, pkg, tags)
	runner, err := newRunner(path)
	if err != nil {
		t.Fatalf("failed to run test binary: %s", err)
	}
	runner.key = key
	runnerMap[key] = runner
	return runner
}

// ForTestBinary returns a *MetaT for the test binary at path, which gosim
// build-tests built. Unlike ForOtherPackage, it does not check that the
// binary is newer than its sources: it is for a binary built once and
// copied to the machines that run it, where every checkout of the sources
// is new.
func ForTestBinary(t *testing.T, path string) *MetaT {
	if gosimruntime.IsSim() {
		t.Fatalf("metatest cannot be used from within gosim")
	}

	runnerMapMu.Lock()
	defer runnerMapMu.Unlock()

	key := "binary " + path
	if runner, ok := runnerMap[key]; ok {
		return runner
	}
	runner, err := newRunner(path)
	if err != nil {
		t.Fatalf("failed to run test binary: %s", err)
	}
	runner.key = key
	runnerMap[key] = runner
	return runner
}

// getCurrentPackageFromWorkingdir guesses the package
// that `go test` is testing from the working directory.
func getCurrentPackageFromWorkingdir() string {
	// go test runs all tests with the working directory set to
	// the current package's source code. Walk upwards to find
	// the go.mod file, and then combine the module path
	// with the relative path to the working directory.
	goModPath, modFile, err := gosimtool.FindGoMod()
	if err != nil {
		log.Fatal(err)
	}
	goModDir := filepath.Dir(goModPath)
	baseDir, err := os.Getwd()
	if err != nil {
		log.Fatal(err)
	}
	relativePkg := strings.TrimPrefix(baseDir, goModDir)
	finalPkg := modFile.Module.Mod.Path + relativePkg
	return finalPkg
}

// ForCurrentPackage returns a *MetaT for the package currently
// being tested by `go test`.
//
// ForCurrentPackage relies on the working directory to identify the current
// package, so if a test changes directories ForCurrentPackage will not work
// correctly.
func ForCurrentPackage(t *testing.T) *MetaT {
	if gosimruntime.IsSim() {
		t.Fatalf("metatest cannot be used from within gosim")
	}

	return ForOtherPackage(t, getCurrentPackageFromWorkingdir())
}

func CheckDeterministic(t *testing.T, mt *MetaT) {
	tests, err := mt.ListTests()
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range tests {
		t.Run(test, func(t *testing.T) {
			run1, err := mt.Run(t, &RunConfig{
				Test: test,
				Seed: 1,
			})
			if err != nil {
				t.Fatal(err)
			}
			run2, err := mt.Run(t, &RunConfig{
				Test: test,
				Seed: 1,
			})
			if err != nil {
				t.Fatal(err)
			}

			if !bytes.Equal(run1.Checksum, run2.Checksum) {
				slog.Error("checksums differ: non-determinism found")
				t.Fail()
				// XXX debug view?
			}
			if !bytes.Equal(run1.LogOutput, run2.LogOutput) {
				slog.Error("logs differ: non-determinism found", "diff", cmp.Diff(run1.LogOutput, run2.LogOutput))
				t.Fail()
			}
		})
	}
}

func CheckSeeds(t *testing.T, mt *MetaT, numSeeds int) {
	tests, err := mt.ListTests()
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range tests {
		t.Run(test, func(t *testing.T) {
			for seed := int64(0); seed < 5; seed++ {
				run, err := mt.Run(t, &RunConfig{
					Test: test,
					Seed: seed,
				})
				if err != nil {
					t.Fatal(err)
				}
				if run.Failed {
					t.Error("failed")
				}
				// XXX: how do we assert run success?
			}
		})
	}
}

func ParseLog(logs []byte) []map[string]any {
	var out []map[string]any

	for _, line := range bytes.Split(logs, []byte("\n")) {
		var log map[string]any
		if err := json.Unmarshal(line, &log); err != nil {
			// TODO: Is this ok?
			continue
		}
		out = append(out, log)
	}

	return out
}

func SimplifyParsedLog(logs []map[string]any) []string {
	var out []string
	for _, log := range logs {
		out = append(out, fmt.Sprintf("%s %s", log["level"], strings.Trim(log["msg"].(string), "\n")))
	}
	return out
}

func MustFindLogValue(logs []map[string]any, msg string, key string) any {
	for _, log := range logs {
		if log["msg"] == msg {
			val, ok := log[key]
			if !ok {
				panic("no matching key")
			}
			return val
		}
	}
	panic("no matching msg")
}

/*
func maybeRunInSubtest(t *testing.T, runInSubtest bool, name string, fun func(t *testing.T)) {
	if runInSubtest {
		t.Run(name, fun)
	} else {
		fun(t)
	}
}

type SimConfig struct {
	Seeds                []int64
	EnableTracer         bool
	CheckDeterminismRuns int // XXX: ensure this also checks logs
	SimSubtest           bool
	SeedSubtests         bool
	RunSubtests          bool
	DontReportFail       bool // rename?

	CaptureLog       bool
	LogLevelOverride string
	// xxx: time limit here? steps limit?
}

func RunNestedTest(t *testing.T, config SimConfig, test Test) []gosimruntime.RunResult {
	if config.CheckDeterminismRuns > 0 && !config.EnableTracer {
		// XXX: automatically set flag?
		panic("must enable tracer when checking determinism")
	}
	if config.CheckDeterminismRuns < 0 {
		panic("check determinism runs must be non-negative")
	}

	// XXX
	// dontReportFail := config.DontReportFail || s.dontReportFail
	dontReportFail := config.DontReportFail

	var results []gosimruntime.RunResult
	maybeRunInSubtest(t, config.SimSubtest, test.Name, func(t *testing.T) {
		for _, seed := range config.Seeds {
			maybeRunInSubtest(t, config.SeedSubtests, fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
				for run := 0; run < 1+config.CheckDeterminismRuns; run++ {
					maybeRunInSubtest(t, config.RunSubtests, fmt.Sprintf("run-%d", run), func(t *testing.T) {
						result := RunInner(test.Test, seed, config.EnableTracer, config.CaptureLog, config.LogLevelOverride, dontReportFail, t)

						if run == 0 {
							results = append(results, result)
						} else {
							prevResult := results[len(results)-1]
							if !bytes.Equal(result.Trace, prevResult.Trace) {
								slog.Error("traces differ: non-determinism found")
								t.Fail()
								// XXX debug view?
							}
							if !bytes.Equal(result.LogOutput, prevResult.LogOutput) {
								slog.Error("logs differ: non-determinism found", "diff", cmp.Diff(result.LogOutput, prevResult.LogOutput))
								t.Fail()
							}
							results = append(results, result)
						}
					})
				}
			})
		}
	})
	return results
}
*/
