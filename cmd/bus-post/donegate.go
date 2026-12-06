package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// The DONE evidence gate: a project named in <home>/state/done-gate.projects (one name per line, # comments) posts a
// DONE only when its text names an evidence file (`evidence: <path>`) that holds a non-empty line for each key below,
// exit 0 and a git sha. A missing list gates no project: the gate is turned on one project at a time; a list that
// cannot be read gates none either, with a warning, so a broken list never blocks every DONE. Names match in any case.
// The evidence must be a regular file; only its first 64 KB are read. Other projects' DONE lines are posted as before
// (aa1a93da).

var (
	evidenceKeys = []string{"item", "sha", "test", "counts", "exit", "where", "readback"}
	evidenceRe   = regexp.MustCompile(`(?:^|\s)evidence:\s*((?:~/|/)[^\s,;·]+)`)
)

const evidenceMax = 64 << 10

var errNotRegular = errors.New("is not a regular file")

// readSmall reads the first 64 KB of a regular file. It opens with O_NONBLOCK, so a FIFO never blocks the open, and
// checks the file it opened (not a path that could change between a stat and the open).
func readSmall(p string) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s %w", p, errNotRegular)
	}
	return io.ReadAll(io.LimitReader(f, evidenceMax))
}

// gatedProjects reads the gate list (its first 64 KB); a missing file is an empty list.
func gatedProjects(home string) (map[string]bool, error) {
	b, err := readSmall(filepath.Join(home, "state", "done-gate.projects"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the DONE gate list: %v", err)
	}
	gated := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		l, _, _ = strings.Cut(l, "#")
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
			gated[l] = true
		}
	}
	return gated, nil
}

// checkDoneEvidence gives why a DONE from project with text may not be posted, or nil. A gate list it cannot read is
// a warning on warn, not a refusal.
func checkDoneEvidence(home, project, text string, warn io.Writer) error {
	gated, err := gatedProjects(home)
	if err != nil {
		fmt.Fprintf(warn, "bus-post: warning: %v; no project is gated\n", err)
		return nil
	}
	if !gated[strings.ToLower(project)] {
		return nil
	}
	fix := fmt.Sprintf("put `evidence: <absolute or ~/ path>` in the text, the file holding one `key: value` line each "+
		"for %s (exit 0, sha 7-40 lower-case hex)", strings.Join(evidenceKeys, ", "))
	why := func(format string, args ...any) error {
		return fmt.Errorf("a DONE from %s needs evidence (state/done-gate.projects): %s; fix: %s",
			project, fmt.Sprintf(format, args...), fix)
	}
	m := evidenceRe.FindStringSubmatch(text)
	if m == nil {
		return why("the text names no evidence: <path>")
	}
	p := expand(strings.TrimRight(m[1], ").,;")) // a path that ends a sentence or a bracket
	b, err := readSmall(p)
	if errors.Is(err, fs.ErrNotExist) {
		return why("no evidence file at %s", p)
	}
	if errors.Is(err, errNotRegular) {
		return why("%v", err)
	}
	if err != nil {
		return why("could not read %s: %v", p, err)
	}
	got := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok {
			if k = strings.TrimSpace(k); got[k] == "" {
				got[k] = strings.TrimSpace(v)
			}
		}
	}
	var lacks []string
	for _, k := range evidenceKeys {
		if got[k] == "" {
			lacks = append(lacks, k)
		}
	}
	switch {
	case len(lacks) > 0:
		return why("%s lacks %s", p, strings.Join(lacks, ", "))
	case got["exit"] != "0":
		return why("%s: exit is %s, not 0", p, got["exit"])
	case !shaRe.MatchString(got["sha"]):
		return why("%s: sha %q is not a git sha", p, got["sha"])
	}
	return nil
}
