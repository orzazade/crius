package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The DONE evidence gate: a project named in <home>/state/done-gate.projects (one name per line, # comments) posts a
// DONE only when its text names an evidence file (`evidence: <path>`) that holds a non-empty line for each key below,
// exit 0 and a git sha. A missing list gates no project: the gate is turned on one project at a time. Other projects'
// DONE lines are posted as before (aa1a93da).

var (
	evidenceKeys = []string{"item", "sha", "test", "counts", "exit", "where", "readback"}
	evidenceRe   = regexp.MustCompile(`(?:^|\s)evidence:\s*((?:~/|/)[^\s,;·]+)`)
)

// gatedProjects reads the gate list; a missing file is an empty list.
func gatedProjects(home string) (map[string]bool, error) {
	b, err := os.ReadFile(filepath.Join(home, "state", "done-gate.projects"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the DONE gate list: %v", err)
	}
	gated := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		l, _, _ = strings.Cut(l, "#")
		if l = strings.TrimSpace(l); l != "" {
			gated[l] = true
		}
	}
	return gated, nil
}

// checkDoneEvidence gives why a DONE from project with text may not be posted, or nil.
func checkDoneEvidence(home, project, text string) error {
	gated, err := gatedProjects(home)
	if err != nil || !gated[project] {
		return err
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
	p := expand(m[1])
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return why("no evidence file at %s", p)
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
