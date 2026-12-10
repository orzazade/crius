package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/testutil"
)

// lastCommit counts a commit on any local branch up to the time given, and refuses a folder that is not the top of its
// own repo: git would read the repo above it.
func TestLastCommitReadsEveryBranchUpToTheTime(t *testing.T) {
	root, _ := testutil.Temp(t)
	repo := testutil.GitRepo(t, filepath.Join(root, "repo"))
	at := func(h int) time.Time { return time.Date(2026, 12, 10, h, 0, 0, 0, time.Local) }
	commit := func(when time.Time, file string) {
		t.Setenv("GIT_COMMITTER_DATE", when.Format(time.RFC3339))
		t.Setenv("GIT_AUTHOR_DATE", when.Format(time.RFC3339))
		testutil.Write(t, filepath.Join(repo, file), file)
		testutil.CommitAll(t, repo)
	}
	commit(at(10), "a")
	testutil.Git(t, repo, "checkout", "-q", "-b", "feature")
	commit(at(12), "b")
	testutil.Git(t, repo, "checkout", "-q", "main")
	for _, c := range []struct{ until, want time.Time }{{at(9), time.Time{}}, {at(11), at(10)}, {at(13), at(12)}} {
		got, err := lastCommit(repo, c.until)
		if err != nil || !got.Equal(c.want) {
			t.Errorf("until %s: got %s, %v; want %s", c.until.Format("15:04"), got, err, c.want)
		}
	}
	if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := lastCommit(filepath.Join(repo, "sub"), at(13)); err == nil || !strings.Contains(err.Error(), "not the top of a git repo") {
		t.Errorf("a folder inside a repo must be refused, got %v", err)
	}
	if _, err := lastCommit(filepath.Join(root, "nowhere"), at(13)); err == nil {
		t.Error("a missing folder must be an error")
	}
}

// The top check compares folders, not spellings: on a case-blind disk another case of the path is the same repo.
func TestLastCommitTakesTheRepoInAnotherCase(t *testing.T) {
	root, _ := testutil.Temp(t)
	repo := testutil.GitRepo(t, filepath.Join(root, "repo"))
	testutil.Write(t, filepath.Join(repo, "a"), "a")
	testutil.CommitAll(t, repo)
	other := filepath.Join(root, "REPO")
	if _, err := os.Stat(other); err != nil {
		t.Skip("this disk tells case apart:", err)
	}
	if got, err := lastCommit(other, time.Now().Add(time.Hour)); err != nil || got.IsZero() {
		t.Fatalf("got %s, %v", got, err)
	}
}

// A git that does not answer makes the repo unread for that run, in gitWait, not a hung run.
func TestLastCommitGivesUpOnAGitThatHangs(t *testing.T) {
	root, _ := testutil.Temp(t)
	bin := filepath.Join(root, "bin")
	testutil.Write(t, filepath.Join(bin, "git"), "#!/bin/sh\nexec sleep 30\n")
	if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := gitWait
	gitWait = 200 * time.Millisecond
	t.Cleanup(func() { gitWait = old })
	start := time.Now()
	_, err := lastCommit(root, time.Now())
	if err == nil || !strings.Contains(err.Error(), "no answer in 200ms") {
		t.Fatalf("want a timeout error, got %v", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("took %s", took)
	}
}
