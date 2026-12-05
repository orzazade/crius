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

// fakeDocker answers like the docker CLI and records the rmi calls. Container c2 vanishes between ps and inspect;
// notPushed tags are missing from their registry.
type fakeDocker struct {
	infoErr   error
	notPushed map[string]bool
	registry  map[string]string // tag -> digest the registry holds; default: the local image's
	rmi       []string
}

func (f *fakeDocker) run(args ...string) ([]byte, error) {
	switch {
	case args[0] == "info":
		return nil, f.infoErr
	case args[0] == "ps":
		return []byte("c1\nc2\n"), nil
	case args[0] == "inspect" && args[len(args)-1] == "c1":
		return []byte("sha256:pg:16\n"), nil
	case args[0] == "inspect" && args[len(args)-1] == "c2":
		return nil, &exec.ExitError{}
	case args[0] == "image" && args[1] == "ls":
		return []byte("sha256:old\nsha256:used\nsha256:local\nsha256:old\n"), nil
	case args[0] == "image" && args[1] == "inspect":
		return []byte(`sha256:rust:1.94 2026-01-01T10:00:00Z ["ghcr.io/x/rust:1.94"]
sha256:pg:16 2026-01-01T10:00:00Z ["ghcr.io/x/pg:16"]
sha256:never-pushed:1 2026-01-01T10:00:00Z ["ghcr.io/x/never-pushed:1"]
sha256:rebuilt:latest 2026-01-01T10:00:00Z ["ghcr.io/x/rebuilt:latest"]
`), nil
	case args[0] == "buildx" && args[1] == "imagetools":
		tag := args[len(args)-1]
		if f.notPushed[tag] {
			return nil, &exec.ExitError{}
		}
		if d, ok := f.registry[tag]; ok {
			return []byte(`"` + d + `"` + "\n"), nil
		}
		return []byte(`"sha256:` + strings.TrimPrefix(tag, "ghcr.io/x/") + `"` + "\n"), nil
	case args[0] == "rmi":
		f.rmi = append(f.rmi, args[1])
		return nil, nil
	}
	return nil, errors.New("unexpected " + strings.Join(args, " "))
}

func TestDockerImagesRemovesOnlyOldUnusedPushed(t *testing.T) {
	f := &fakeDocker{notPushed: map[string]bool{"ghcr.io/x/never-pushed:1": true},
		registry: map[string]string{"ghcr.io/x/rebuilt:latest": "sha256:other"}}
	var out bytes.Buffer
	if err := dockerImages(f.run, time.Date(2026, 12, 6, 4, 30, 0, 0, time.UTC), false, &out); err != nil {
		t.Fatal(err)
	}
	// pg: container c1 runs it. never-pushed: the registry does not have it. rebuilt: the registry's tag is a
	// different image (built here, never pushed), so a pull would not give this one back.
	if !slices.Equal(f.rmi, []string{"ghcr.io/x/rust:1.94"}) {
		t.Fatalf("rmi %v", f.rmi)
	}
}

func TestDockerImagesDryRunListsWithoutRemoving(t *testing.T) {
	f := &fakeDocker{}
	var out bytes.Buffer
	if err := dockerImages(f.run, time.Date(2026, 12, 6, 4, 30, 0, 0, time.UTC), true, &out); err != nil {
		t.Fatal(err)
	}
	if len(f.rmi) != 0 || !strings.Contains(out.String(), "would remove") || !strings.Contains(out.String(), "ghcr.io/x/rust:1.94") {
		t.Fatalf("rmi %v out %q", f.rmi, out.String())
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

func TestDockerCallTimesOut(t *testing.T) {
	start := time.Now()
	_, err := runLimited(200*time.Millisecond, "/bin/sleep", "5")
	if err == nil || !strings.Contains(err.Error(), "timed out") || time.Since(start) > 3*time.Second {
		t.Fatalf("err %v after %v: a hung docker call must fail loudly and soon", err, time.Since(start))
	}
}
