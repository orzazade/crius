package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/testutil"
	"github.com/orzazade/crius/internal/wakewatch"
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

// The box script, run here by sh on made-up files: it gives each GOAL's text, only the lines of the senders asked for
// (a line from anyone else, even one that names the lead, is left out), and the newest commit up to Until. A part it
// cannot read, or output cut short, is an error naming it: never an empty, quiet result.
func TestTheBoxScriptReadsGoalBusAndCommit(t *testing.T) {
	root, _ := testutil.Temp(t)
	repo := testutil.GitRepo(t, filepath.Join(root, "repo"))
	when := time.Date(2026, 12, 10, 13, 54, 41, 0, time.Local)
	t.Setenv("GIT_COMMITTER_DATE", when.Format(time.RFC3339))
	t.Setenv("GIT_AUTHOR_DATE", when.Format(time.RFC3339))
	testutil.Write(t, filepath.Join(repo, "a"), "a")
	testutil.CommitAll(t, repo)
	goalPath := filepath.Join(root, "it's STATUS.md") // a quote in a path must not break the script
	goalText := "# hunt\n\n## GOAL (2026-12-06 02:24)\nGoal: x\n- [ ] W1\n"
	testutil.Write(t, goalPath, goalText)
	bus := filepath.Join(root, "hunt.log")
	testutil.Write(t, bus, "2026-12-10T12:00 INFO crius:lead -> acme-hunt:lead — lead, go\n"+
		"2026-12-10T12:01 DONE acme-hunt:lead -> crius:lead — first\n"+
		"2026-12-10T12:02 INFO LEAD -> crius:lead — short name\n"+
		"2026-12-10T12:03 INFO acme-hunt:qa -> crius:lead — not the lead\n")
	r := wakewatch.BetRead{Goals: []string{goalPath}, Bus: bus, Senders: []string{"acme-hunt:lead", "lead"}, Repos: []string{repo},
		Until: when.Add(time.Hour)}
	run := func(r wakewatch.BetRead) (wakewatch.BetFound, error) {
		out, err := exec.Command("sh", "-c", betScript(r)).Output()
		if err != nil {
			t.Fatalf("script: %v", err)
		}
		return parseBetOut(out, r)
	}
	got, err := run(r)
	if err != nil {
		t.Fatal(err)
	}
	if got.Goals[goalPath] != strings.TrimSuffix(goalText, "\n") && got.Goals[goalPath] != goalText {
		t.Errorf("goal text: %q", got.Goals[goalPath])
	}
	if want := "2026-12-10T12:01 DONE acme-hunt:lead -> crius:lead — first\n2026-12-10T12:02 INFO LEAD -> crius:lead — short name\n"; string(got.Bus) != want {
		t.Errorf("bus lines: %q, want %q", got.Bus, want)
	}
	if !got.Commit.Equal(when) {
		t.Errorf("commit %s, want %s", got.Commit, when)
	}
	r.Until = when.Add(-time.Hour)
	if got, err := run(r); err != nil || !got.Commit.IsZero() {
		t.Errorf("a commit after Until counts: %s, %v", got.Commit, err)
	}
	// review P2: a replay (-now) keeps the newest lines up to Until, not today's newest: 60 later lines must not hide 12:01
	late := "2026-12-10T12:01 DONE acme-hunt:lead -> crius:lead — first\n"
	for i := 0; i < 60; i++ {
		late += fmt.Sprintf("2026-12-11T10:%02d INFO acme-hunt:lead -> crius:lead — later %d\n", i, i)
	}
	testutil.Write(t, bus, late)
	r.Until = time.Date(2026, 12, 10, 12, 30, 0, 0, time.Local)
	if got, err := run(r); err != nil || !strings.Contains(string(got.Bus), "— first") || strings.Contains(string(got.Bus), "later") {
		t.Errorf("replay at 12:30 must keep the 12:01 line and no later one, got %q, %v", got.Bus, err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.Until = when.Add(time.Hour)
	for name, c := range map[string]struct {
		change func(*wakewatch.BetRead)
		want   string
	}{
		"goal gone": {func(r *wakewatch.BetRead) { r.Goals = []string{filepath.Join(root, "none.md")} }, "none.md"},
		"bus gone":  {func(r *wakewatch.BetRead) { r.Bus = filepath.Join(root, "none.log") }, "none.log"},
		"no repo":   {func(r *wakewatch.BetRead) { r.Repos = []string{filepath.Join(root, "nowhere")} }, "nowhere"},
		"not top":   {func(r *wakewatch.BetRead) { r.Repos = []string{filepath.Join(repo, "sub")} }, "not the top of a git repo"},
	} {
		rr := r
		c.change(&rr)
		if _, err := run(rr); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want an error naming %q, got %v", name, c.want, err)
		}
	}
	out, err := exec.Command("sh", "-c", betScript(r)).Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(out), "\nend\n") {
		t.Fatalf("no end line: %q", out)
	}
	cut := out[:len(out)-len("end\n")]
	if _, err := parseBetOut(cut, r); err == nil || !strings.Contains(err.Error(), "cut short") {
		t.Errorf("output with no end line must be an error, got %v", err)
	}
}

// A repo shared with other teams counts only its bet's branches: "<repo>#crius-next/*" reads the commits on branches
// under crius-next/ (12-12: the crius-next lead's crius work is on crius-next/* branches of the crius repo).
func TestLastCommitCanCountOnlyTheBranchesUnderAPattern(t *testing.T) {
	root, _ := testutil.Temp(t)
	repo := testutil.GitRepo(t, filepath.Join(root, "repo"))
	at := func(h int) time.Time { return time.Date(2026, 12, 10, h, 0, 0, 0, time.Local) }
	commit := func(when time.Time, file string) {
		t.Setenv("GIT_COMMITTER_DATE", when.Format(time.RFC3339))
		t.Setenv("GIT_AUTHOR_DATE", when.Format(time.RFC3339))
		testutil.Write(t, filepath.Join(repo, file), file)
		testutil.CommitAll(t, repo)
	}
	commit(at(9), "a")
	testutil.Git(t, repo, "checkout", "-q", "-b", "crius-next/x")
	commit(at(10), "b")
	testutil.Git(t, repo, "checkout", "-q", "-b", "other/y")
	commit(at(13), "c")
	got, err := lastCommit(repo+"#crius-next/*", at(14))
	if err != nil || !got.Equal(at(10)) {
		t.Fatalf("crius-next/* only: got %s, %v; want %s (other/y at 13:00 is another team's)", got, err, at(10))
	}
	if got, err := lastCommit(repo, at(14)); err != nil || !got.Equal(at(13)) {
		t.Fatalf("no pattern still reads every branch: got %s, %v", got, err)
	}
}
