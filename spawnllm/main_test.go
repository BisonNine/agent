/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package spawnllm

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

// The test binary doubles as a fake codex CLI, so the mock runs on every
// platform: started with mockCodexEventsEnv set, it prints those events and
// exits instead of running the tests.
const (
	mockCodexEventsEnv = "SPAWNLLM_TEST_MOCK_CODEX_EVENTS"
	mockCodexArgsEnv   = "SPAWNLLM_TEST_MOCK_CODEX_ARGS"
)

func TestMain(m *testing.M) {
	if events, ok := os.LookupEnv(mockCodexEventsEnv); ok {
		os.Exit(runMockCodexCLI(events))
	}
	os.Exit(m.Run())
}

// runMockCodexCLI drains the prompt from stdin, writes its arguments, joined
// by spaces, to the file named by mockCodexArgsEnv when that is set, and
// prints events, one per line.
func runMockCodexCLI(events string) int {
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if path := os.Getenv(mockCodexArgsEnv); path != "" {
		if err := os.WriteFile(path, []byte(strings.Join(os.Args[1:], " ")+"\n"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	fmt.Print(events)
	return 0
}

// mockCodexEnv is the provider environment that makes the test binary act as
// a codex CLI printing events and, when argsPath is not empty, recording its
// arguments there.
func mockCodexEnv(events []string, argsPath string) map[string]string {
	var sb strings.Builder
	for _, event := range events {
		sb.WriteString(event)
		sb.WriteByte('\n')
	}
	env := map[string]string{mockCodexEventsEnv: sb.String()}
	if argsPath != "" {
		env[mockCodexArgsEnv] = argsPath
	}
	return env
}
