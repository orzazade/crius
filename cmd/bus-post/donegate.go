package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"

	evfile "github.com/orzazade/crius/internal/evidence"
)

// The DONE evidence gate: a project named in <home>/state/done-gate.projects (one name per line, # comments) posts a
// DONE only when its text names an evidence file (`evidence: <path>`) that holds a non-empty line for each key below,
// exit 0 and a git sha. A missing list gates no project: the gate is turned on one project at a time; a list that
// cannot be read gates none either, with a warning, so a broken list never blocks every DONE. Names match in any case.
// The evidence must be a regular file; only its first 64 KB are read (package evidence, which crius-ingest reads too).
// Other projects' DONE lines are posted as before (aa1a93da).

// gatedProjects reads the gate list (its first 64 KB); a missing file is an empty list.
func gatedProjects(home string) (map[string]bool, error) {
	b, _, err := evfile.ReadSmall(filepath.Join(home, "state", "done-gate.projects"))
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
		"for %s (exit 0, sha 7-40 lower-case hex)", strings.Join(evfile.Keys, ", "))
	why := func(format string, args ...any) error {
		return fmt.Errorf("a DONE from %s needs evidence (state/done-gate.projects): %s; fix: %s",
			project, fmt.Sprintf(format, args...), fix)
	}
	p := evfile.Path(text)
	if p == "" {
		return why("the text names no evidence: <path>")
	}
	got, _, err := evfile.Read(p)
	if err != nil {
		return why("%v", err)
	}
	if problem := evfile.Problem(p, got); problem != "" {
		return why("%s", problem)
	}
	return nil
}
