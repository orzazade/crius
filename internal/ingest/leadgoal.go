package ingest

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/orzazade/crius/internal/goal"
)

// ReadGoal reads a lead's GOAL block from its status file, or from the git object when the lead names one (its
// committed copy, not a checkout's). An object git cannot read is an error, never LOST. The digest and bus-post (which
// refuses a lead's DONE while this fails) read through this one function, so bus-post never refuses a block the digest
// reads.
func ReadGoal(l Lead) (*goal.Goal, error) {
	if l.Repo == "" {
		return goal.ReadGoal(l.StatusFile)
	}
	b, err := GitStatus(l)
	if err != nil {
		return nil, err
	}
	g, err := goal.ParseGoal(string(b))
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", l.Repo, l.StatusFile, err)
	}
	return g, nil
}

// GitStatus reads the git object a lead names as its status file (l.Repo set), as the GOAL block is read from it.
func GitStatus(l Lead) ([]byte, error) {
	var out, errb bytes.Buffer
	// --end-of-options: an object from projects.toml that starts with '-' is never read as an option.
	cmd := exec.Command("git", "-C", l.Repo, "cat-file", "blob", "--end-of-options", l.StatusFile)
	// A GIT_DIR (or another repo variable) inherited from the caller would win over -C and read another repo's object
	// (review of the bus-post goal check: a git hook or wrapper calling bus-post).
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return slices.ContainsFunc([]string{"GIT_DIR=", "GIT_WORK_TREE=", "GIT_COMMON_DIR=", "GIT_OBJECT_DIRECTORY=",
			"GIT_ALTERNATE_OBJECT_DIRECTORIES=", "GIT_INDEX_FILE=", "GIT_NAMESPACE="}, func(p string) bool {
			return strings.HasPrefix(kv, p)
		})
	})
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		why, _, _ := strings.Cut(strings.TrimSpace(errb.String()), "\n") // one report line
		if len(why) > 200 {
			why = why[:200] + "…"
		}
		return nil, fmt.Errorf("%s %s: git cat-file: %v: %s", l.Repo, l.StatusFile, err, why)
	}
	return out.Bytes(), nil
}
