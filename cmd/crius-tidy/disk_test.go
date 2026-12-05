package main

import (
	"bytes"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/tidy"
)

func TestRunDiskWithoutOpenFilesRunsNoRule(t *testing.T) {
	ran := false
	rules := []diskRule{{"r", func(time.Time, []string, bool) (tidy.ScratchResult, error) {
		ran = true
		return tidy.ScratchResult{}, nil
	}}}
	var out bytes.Buffer
	rc := runDisk(t.TempDir(), rules, time.Now(), func() ([]byte, error) { return nil, errors.New("lsof failed") }, nil, false, &out)
	if rc != 1 || ran || !strings.Contains(out.String(), "no disk rule ran") {
		t.Fatalf("rc %d ran %v out %q", rc, ran, out.String())
	}
}

func TestRunDiskPartialLsofStillRuns(t *testing.T) {
	var got []string
	rules := []diskRule{{"r", func(_ time.Time, open []string, _ bool) (tidy.ScratchResult, error) {
		got = open
		return tidy.ScratchResult{}, nil
	}}}
	var out bytes.Buffer
	rc := runDisk(t.TempDir(), rules, time.Now(), func() ([]byte, error) { return []byte("p1\nn/x/y\n"), errors.New("exit 1") }, nil, true, &out)
	if rc != 0 || !slices.Equal(got, []string{"/x/y"}) {
		t.Fatalf("rc %d open %v", rc, got)
	}
}

func TestRunDiskRuleErrorAlerts(t *testing.T) {
	rules := []diskRule{{"r", func(time.Time, []string, bool) (tidy.ScratchResult, error) {
		return tidy.ScratchResult{}, errors.New("boom")
	}}}
	var out bytes.Buffer
	rc := runDisk(t.TempDir(), rules, time.Now(), func() ([]byte, error) { return []byte("n/a\n"), nil }, nil, true, &out)
	if rc != 1 || !strings.Contains(out.String(), "r: boom") {
		t.Fatalf("rc %d out %q", rc, out.String())
	}
}

// fakeDocker answers like the docker CLI from a table and records the rmi calls.
type fakeDocker struct {
	infoErr error
	rmi     []string
}

func (f *fakeDocker) run(args ...string) ([]byte, error) {
	switch args[0] {
	case "info":
		return nil, f.infoErr
	case "ps":
		return []byte("c1\n"), nil
	case "inspect":
		return []byte("sha256:used\n"), nil
	case "image":
		if args[1] == "ls" {
			return []byte("sha256:old\nsha256:used\n"), nil
		}
		return []byte("sha256:old 2026-01-01 10:00:00 +0000 UTC [\"rust:1.94\"]\nsha256:used 2026-01-01 10:00:00 +0000 UTC [\"pg:16\"]\n"), nil
	case "rmi":
		f.rmi = append(f.rmi, args[1])
		return nil, nil
	}
	return nil, errors.New("unexpected " + strings.Join(args, " "))
}

func TestDockerImagesRemovesOnlyOldUnused(t *testing.T) {
	f := &fakeDocker{}
	var out bytes.Buffer
	if err := dockerImages(f.run, time.Date(2026, 12, 6, 4, 30, 0, 0, time.UTC), false, &out); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.rmi, []string{"rust:1.94"}) {
		t.Fatalf("rmi %v", f.rmi)
	}
}

func TestDockerImagesNotRunningSkipsButMissingCommandFails(t *testing.T) {
	var out bytes.Buffer
	notRunning := &fakeDocker{infoErr: &exec.ExitError{}}
	if err := dockerImages(notRunning.run, time.Now(), false, &out); err != nil || len(notRunning.rmi) != 0 {
		t.Fatalf("docker not running must skip quietly: %v", err)
	}
	missing := &fakeDocker{infoErr: exec.ErrNotFound}
	if err := dockerImages(missing.run, time.Now(), false, &out); err == nil {
		t.Fatal("a docker command that cannot run must fail loudly, not look like 'not running'")
	}
}
