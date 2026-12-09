/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package spawnllm

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary doubles as a fake CLI, so the CLI providers' tests run the
// same way on every platform. Started with fakeCLIEnv naming a fakeCLISpec
// file, it acts out that spec and exits instead of running the tests; started
// with fakeChildEnv set, it is the long-lived child such a fake CLI spawns.
const (
	fakeCLIEnv   = "SPAWNLLM_TEST_FAKE_CLI"
	fakeChildEnv = "SPAWNLLM_TEST_FAKE_CLI_CHILD"

	// fakeSleep is how long a blocking fake CLI or its child sleeps: far
	// longer than any test waits, so only a kill ends it.
	fakeSleep = 60 * time.Second
)

func TestMain(m *testing.M) {
	if child, ok := os.LookupEnv(fakeChildEnv); ok {
		os.Exit(runFakeChild(child))
	}
	if spec, ok := os.LookupEnv(fakeCLIEnv); ok {
		os.Exit(runFakeCLI(spec))
	}
	// Started as a CLI but without its spec (a provider dropped the
	// environment): stop rather than run the whole suite again, recursively.
	for _, arg := range os.Args[1:] {
		if !strings.HasPrefix(arg, "-test.") {
			fmt.Fprintln(os.Stderr, "fake cli: spec env missing")
			os.Exit(2)
		}
	}
	os.Exit(m.Run())
}

// fakeCLISpec is what a fake CLI does, in this order: start Child (first,
// so it is running as early as possible); record its arguments, environment
// and stdin in Record; write Stdout then
// StdoutZeros zero bytes; write Stderr then StderrZeros zero bytes; if Block,
// wait for Child (or sleep when there is none); exit with Exit.
type fakeCLISpec struct {
	Record      string     `json:"record"`
	Child       *fakeChild `json:"child,omitempty"`
	Stdout      string     `json:"stdout,omitempty"`
	StdoutZeros int        `json:"stdout_zeros,omitempty"`
	Stderr      string     `json:"stderr,omitempty"`
	StderrZeros int        `json:"stderr_zeros,omitempty"`
	Block       bool       `json:"block,omitempty"`
	Exit        int        `json:"exit,omitempty"`
}

// fakeChild is a child of the fake CLI. It inherits the CLI's stdout and
// stderr, writes its pid to PIDFile once it is ready, and sleeps. With
// IgnoreTerm it ignores SIGTERM (Unix only; Windows has no such signal).
type fakeChild struct {
	PIDFile    string `json:"pid_file"`
	IgnoreTerm bool   `json:"ignore_term,omitempty"`
}

// runFakeCLI acts out the spec in the file at path.
func runFakeCLI(path string) int {
	code, err := fakeCLIMain(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake cli:", err)
		return 125
	}
	return code
}

// startFakeChild starts the test binary as the fake CLI's long-lived child,
// sharing the fake's stdout and stderr.
func startFakeChild(c *fakeChild) (*exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	childSpec, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	child := exec.Command(self)
	child.Env = append(os.Environ(), fakeChildEnv+"="+string(childSpec))
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr
	if err = child.Start(); err != nil {
		return nil, err
	}
	return child, nil
}

// fakeCLIMain acts out the spec at path and returns its exit code.
func fakeCLIMain(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	var spec fakeCLISpec
	if err = json.Unmarshal(raw, &spec); err != nil {
		return 0, err
	}
	var child *exec.Cmd
	if spec.Child != nil {
		if child, err = startFakeChild(spec.Child); err != nil {
			return 0, err
		}
	}
	stdin, err := io.ReadAll(os.Stdin)
	if err != nil {
		return 0, err
	}
	records := map[string]string{
		"args":  strings.Join(os.Args[1:], "\n") + "\n",
		"env":   strings.Join(os.Environ(), "\n") + "\n",
		"stdin": string(stdin),
	}
	for name, content := range records {
		if err := os.WriteFile(filepath.Join(spec.Record, name), []byte(content), 0o600); err != nil {
			return 0, err
		}
	}
	if _, err := io.WriteString(os.Stdout, spec.Stdout); err != nil {
		return 0, err
	}
	if _, err := os.Stdout.Write(make([]byte, spec.StdoutZeros)); err != nil {
		return 0, err
	}
	if _, err := io.WriteString(os.Stderr, spec.Stderr); err != nil {
		return 0, err
	}
	if _, err := os.Stderr.Write(make([]byte, spec.StderrZeros)); err != nil {
		return 0, err
	}
	if spec.Block {
		if child != nil {
			child.Wait() //nolint:errcheck // only a kill ends the wait
		} else {
			time.Sleep(fakeSleep)
		}
	}
	return spec.Exit, nil
}

// runFakeChild is the fake CLI's child: it ignores SIGTERM if asked, then
// writes its pid (so a pid on file means the child is ready) and sleeps.
func runFakeChild(specJSON string) int {
	var spec fakeChild
	if err := json.Unmarshal([]byte(specJSON), &spec); err != nil {
		fmt.Fprintln(os.Stderr, "fake cli child:", err)
		return 125
	}
	if spec.IgnoreTerm {
		signal.Ignore(syscall.SIGTERM)
	}
	// Write then rename, so a reader never sees a partial pid.
	tmp := spec.PIDFile + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "fake cli child:", err)
		return 125
	}
	if err := os.Rename(tmp, spec.PIDFile); err != nil {
		fmt.Fprintln(os.Stderr, "fake cli child:", err)
		return 125
	}
	time.Sleep(fakeSleep)
	return 0
}

// fakeCLI is the test binary set up as a CLI acting out one spec.
type fakeCLI struct {
	// command is the path to give a provider as its CLI.
	command string
	// env is the provider environment that selects the spec.
	env map[string]string
	dir string
}

// newFakeCLI writes spec for the test binary to act out when a provider runs
// it as fake.command with fake.env.
func newFakeCLI(t *testing.T, spec fakeCLISpec) *fakeCLI {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	spec.Record = dir
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "spec.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return &fakeCLI{command: self, env: map[string]string{fakeCLIEnv: path}, dir: dir}
}

// fakeRun is what a fake CLI saw: its arguments, environment and stdin.
type fakeRun struct {
	args  []string
	env   map[string]string
	stdin string
}

// seen returns what the fake CLI recorded; it fails the test if the CLI did
// not run.
func (f *fakeCLI) seen(t *testing.T) fakeRun {
	t.Helper()
	var r fakeRun
	raw, err := os.ReadFile(filepath.Join(f.dir, "args"))
	if err != nil {
		t.Fatalf("the CLI did not run: %v", err)
	}
	r.args = strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	raw, err = os.ReadFile(filepath.Join(f.dir, "env"))
	if err != nil {
		t.Fatal(err)
	}
	r.env = map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\n"), "\n") {
		k, v, _ := strings.Cut(line, "=")
		r.env[k] = v
	}
	raw, err = os.ReadFile(filepath.Join(f.dir, "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	r.stdin = string(raw)
	return r
}

// argLine returns the fake CLI's arguments joined by spaces, as
// echo "$@" writes them.
func (f *fakeCLI) argLine(t *testing.T) string {
	t.Helper()
	return strings.Join(f.seen(t).args, " ")
}

// eventLines joins events into a stream, one per line.
func eventLines(events ...string) string {
	return strings.Join(events, "\n") + "\n"
}
