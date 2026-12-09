/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package models

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeCLIOutEnv, when set, makes the test binary act as a CLI model (see
// fakeCLI): it records its arguments and environment in the directory named,
// one per line, and prints an empty JSON result.
const fakeCLIOutEnv = "MODELS_TEST_FAKE_CLI_OUT"

func TestMain(m *testing.M) {
	if out := os.Getenv(fakeCLIOutEnv); out != "" {
		os.Exit(fakeCLIMain(out))
	}
	os.Exit(m.Run())
}

func fakeCLIMain(out string) int {
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	record := func(name string, lines []string) error {
		var b strings.Builder
		for _, l := range lines {
			b.WriteString(l + "\n")
		}
		return os.WriteFile(filepath.Join(out, name), []byte(b.String()), 0o600)
	}
	if err := record("args", os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := record("env", os.Environ()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("{}")
	return 0
}
