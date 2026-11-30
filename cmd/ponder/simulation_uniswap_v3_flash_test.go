//go:build simulation

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestSimulationUniswapV3Flash(t *testing.T) {
	if os.Getenv("PONDER_TEST_POSTGRES") == "" {
		t.Fatal("set PONDER_TEST_POSTGRES to a disposable PostgreSQL database")
	}
	setProjectBuildFlags(t)
	ctx := t.Context()
	root := generatedGoTemplate(t, ctx, "uniswap-v3-flash")
	dir := filepath.Join("..", "..", "parity", "simulation", "project-uniswap-v3-flash")
	for _, name := range []string{"testdata/replay_test.go", "archive.json.gz", "reference.json"} {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, filepath.Base(name)), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			t.Setenv("PONDER_DATABASE_SCHEMA", templateDatabase(t, t.Context(), dialect))
			cmd := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-v", "-run", "^TestFlashHistory$", ".")
			cmd.Dir = root
			out, err := cmd.CombinedOutput()
			t.Logf("%s", out)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
