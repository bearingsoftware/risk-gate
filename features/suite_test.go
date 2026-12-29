// Package features_test runs the built risk-gate binary against a fake GitHub on loopback.
package features_test

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cucumber/godog"
)

var binary string

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "risk-gate-features-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	binary = filepath.Join(dir, "risk-gate")
	build := exec.CommandContext(context.Background(), "go", "build", "-o", binary, "../cmd/risk-gate")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "building risk-gate:", err)
		return 1
	}
	return m.Run()
}

func TestFeatures(t *testing.T) {
	watchSources(t)
	suite := godog.TestSuite{
		ScenarioInitializer: initScenario,
		Options:             &godog.Options{Format: "pretty", Paths: []string{"."}, TestingT: t, Strict: true},
	}
	if suite.Run() != 0 {
		t.Fatal("feature scenarios failed")
	}
}

// watchSources opens the binary's sources so go test does not serve a cached
// pass after they change: what the go build subprocess reads is not tracked.
func watchSources(t *testing.T) {
	t.Helper()
	for _, root := range []string{"../cmd", "../internal", "../weights", "../prompts", "../go.mod"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			if _, err := f.Stat(); err != nil {
				return err
			}
			return f.Close()
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
