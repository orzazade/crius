package tidy

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var scratchNow = time.Date(2026, 11, 30, 4, 30, 0, 0, time.Local)

// session makes root/<project>/<id>/scratchpad/f (n bytes) and sets every time in it to age ago.
func session(t *testing.T, root, project, id string, n int, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(root, project, uuid(id))
	if err := os.MkdirAll(filepath.Join(dir, "scratchpad"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scratchpad", "f"), make([]byte, n), 0o600); err != nil {
		t.Fatal(err)
	}
	age2(t, dir, age)
	return dir
}

// uuid turns a test name into a session id, as Claude Code names session folders.
func uuid(name string) string {
	var h uint32
	for _, c := range name {
		h = h*31 + uint32(c)
	}
	return fmt.Sprintf("%08x-0000-4000-8000-000000000000", h)
}

func noTurn(string, string) time.Time { return time.Time{} }

// age2 sets the times of everything under dir to age ago.
func age2(t *testing.T, dir string, age time.Duration) {
	t.Helper()
	at := scratchNow.Add(-age)
	if err := filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, at, at)
	}); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// Owner 11-30: "all of these sessions tests fill and never clean up". A session scratchpad nobody has touched for
// three days goes, with a clean landed worktree in it (its entry in the main repo goes too); one with uncommitted
// work, commits on no branch, unpushed commits in a clone, or a process working in it stays and is named; one
// touched within three days stays silently.
func TestScratchpadsRemovesIdleSessionsAndHoldsWork(t *testing.T) {
	root := real(t, t.TempDir())
	day := 24 * time.Hour
	old := session(t, root, "-proj-a", "old", 1000, 4*day)
	fresh := session(t, root, "-proj-a", "fresh", 10, day)
	busy := session(t, root, "-proj-b", "busy", 10, 5*day)

	// A main repo outside the scratch root, with a clean worktree and a dirty worktree inside two old sessions.
	repo := filepath.Join(real(t, t.TempDir()), "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q", "-b", "main")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "one")
	landed := session(t, root, "-proj-c", "landed", 10, 0)
	git(t, repo, "worktree", "add", "-q", filepath.Join(landed, "scratchpad", "wt"), "-b", "landed")
	if err := os.MkdirAll(filepath.Join(landed, "scratchpad", "wt", "node_modules", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(landed, "scratchpad", "wt", "node_modules", "x", "big.js"), make([]byte, 500), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(landed, "scratchpad", "wt", ".gitignore"), []byte("node_modules\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, filepath.Join(landed, "scratchpad", "wt"), "add", ".gitignore")
	git(t, filepath.Join(landed, "scratchpad", "wt"), "commit", "-q", "-m", "ignore")
	age2(t, landed, 4*day)
	dirty := session(t, root, "-proj-c", "dirty", 10, 0)
	git(t, repo, "worktree", "add", "-q", filepath.Join(dirty, "scratchpad", "wt"), "-b", "dirty")
	if err := os.WriteFile(filepath.Join(dirty, "scratchpad", "wt", "new.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	age2(t, dirty, 4*day)
	detached := session(t, root, "-proj-c", "detached", 10, 0)
	git(t, repo, "worktree", "add", "-q", "--detach", filepath.Join(detached, "scratchpad", "wt"))
	git(t, filepath.Join(detached, "scratchpad", "wt"), "commit", "-q", "--allow-empty", "-m", "lost")
	age2(t, detached, 4*day)
	clone := session(t, root, "-proj-d", "clone", 10, 0)
	git(t, root, "clone", "-q", repo, filepath.Join(clone, "scratchpad", "c"))
	git(t, filepath.Join(clone, "scratchpad", "c"), "commit", "-q", "--allow-empty", "-m", "unpushed")
	age2(t, clone, 4*day)
	// Review P1: work parked in refs/wip (branches all pushed) is work.
	wip := session(t, root, "-proj-d", "wip", 10, 0)
	wc := filepath.Join(wip, "scratchpad", "c")
	git(t, root, "clone", "-q", repo, wc)
	git(t, wc, "commit", "-q", "--allow-empty", "-m", "parked")
	git(t, wc, "update-ref", "refs/wip/x", "HEAD")
	git(t, wc, "reset", "-q", "--hard", "origin/main")
	age2(t, wip, 4*day)
	// Review P1: a bare repo may be the remote the clone beside it pushed to.
	bare := session(t, root, "-proj-d", "bare", 10, 0)
	git(t, root, "clone", "-q", "--bare", repo, filepath.Join(bare, "scratchpad", "origin.git"))
	age2(t, bare, 4*day)
	// Review P2: a repo that hides untracked files still has them.
	hidden := session(t, root, "-proj-d", "hidden", 10, 0)
	hc := filepath.Join(hidden, "scratchpad", "c")
	git(t, root, "clone", "-q", repo, hc)
	git(t, hc, "config", "status.showUntrackedFiles", "no")
	if err := os.WriteFile(filepath.Join(hc, "new.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	age2(t, hidden, 4*day)
	// Review P2: a clean clone with a linked worktree in another session keeps that worktree's git data.
	owner := session(t, root, "-proj-e", "owner", 10, 0)
	oc := filepath.Join(owner, "scratchpad", "c")
	git(t, root, "clone", "-q", repo, oc)
	other := session(t, root, "-proj-e", "other", 10, 0)
	git(t, oc, "worktree", "add", "-q", filepath.Join(other, "scratchpad", "w"), "-b", "w", "origin/main")
	age2(t, owner, 4*day)
	// A read-only folder (a Go module cache does that) is removed too.
	ro := session(t, root, "-proj-f", "ro", 10, 4*day)
	if err := os.Chmod(filepath.Join(ro, "scratchpad"), 0o500); err != nil {
		t.Fatal(err)
	}

	// Review 2 P1: only Claude Code's own folders are swept. A clone an agent made in the root itself, a folder not
	// named like a session, and a session folder inside a git work tree stay.
	byHand := filepath.Join(root, "myclone")
	git(t, root, "clone", "-q", repo, byHand)
	if err := os.WriteFile(filepath.Join(byHand, "work.go"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	age2(t, byHand, 4*day)
	notSession := filepath.Join(root, "-proj-g", "notes")
	if err := os.MkdirAll(notSession, 0o700); err != nil {
		t.Fatal(err)
	}
	age2(t, notSession, 4*day)
	inTree := filepath.Join(root, "-proj-h")
	git(t, root, "init", "-q", inTree)
	treeSession := session(t, root, "-proj-h", "tree", 10, 4*day)
	// Review 2 P2: a session whose transcript is still written keeps its quiet folder.
	talking := session(t, root, "-proj-i", "talking", 10, 4*day)
	turn := func(project, id string) time.Time {
		if project == "-proj-i" && id == filepath.Base(talking) {
			return scratchNow.Add(-time.Hour)
		}
		return time.Time{}
	}

	dryRun, err := Scratchpads(root, scratchNow, 3*day, []string{busy + "/scratchpad/f", "/elsewhere"}, turn, true)
	if err != nil || len(dryRun.Removed) != 3 {
		t.Fatalf("dry run %+v %v", dryRun, err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("the dry run removed:", err)
	}
	r, err := Scratchpads(root, scratchNow, 3*day, []string{busy + "/scratchpad/f", "/elsewhere"}, turn, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{old, landed, ro}; !slices.Equal(sorted(r.Removed), want) {
		t.Fatalf("removed %v, want %v", r.Removed, want)
	}
	if r.Bytes < 1000 {
		t.Fatalf("bytes %d", r.Bytes)
	}
	why := map[string]string{}
	for _, h := range r.Held {
		why[h.Path] = h.Why
	}
	for dir, want := range map[string]string{
		busy:        "a process works in it",
		dirty:       "uncommitted work in " + filepath.Join(dirty, "scratchpad", "wt"),
		detached:    "commits on no branch in " + filepath.Join(detached, "scratchpad", "wt"),
		clone:       "commits no remote has in " + filepath.Join(clone, "scratchpad", "c"),
		wip:         "commits no remote has in " + wc,
		bare:        "a bare repo in " + filepath.Join(bare, "scratchpad", "origin.git"),
		hidden:      "uncommitted work in " + hc,
		owner:       "a worktree of " + oc + " lives outside it",
		treeSession: "it is inside the git work tree " + inTree,
	} {
		if !strings.HasPrefix(why[dir], want) {
			t.Errorf("held %s: %q, want %q", dir, why[dir], want)
		}
	}
	if len(r.Held) != 9 || r.Kept != 3 { // kept: fresh, talking, and other (changed by the worktree add)
		t.Fatalf("held %+v kept %d", r.Held, r.Kept)
	}
	for _, gone := range []string{old, landed, ro} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s still there: %v", gone, err)
		}
	}
	for _, kept := range []string{fresh, busy, dirty, detached, clone, wip, bare, hidden, owner, other, filepath.Join(byHand, "work.go"), filepath.Join(byHand, ".git"), notSession, treeSession, talking} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s gone: %v", kept, err)
		}
	}
	out, err := exec.Command("git", "-C", repo, "worktree", "list", "--porcelain").Output()
	if err != nil || strings.Contains(string(out), landed) || !strings.Contains(string(out), dirty) {
		t.Fatalf("worktree list %s %v", out, err)
	}
}

// A scratch root that cannot be read is an error, never "nothing to do".
func TestScratchpadsMissingRootIsAnError(t *testing.T) {
	if _, err := Scratchpads(filepath.Join(t.TempDir(), "none"), scratchNow, time.Hour, nil, noTurn, false); err == nil {
		t.Fatal("no error")
	}
}

// lsof -Fn gives p<pid>, f<fd> and n<path> lines; only the paths count.
func TestOpenPathsReadsLsof(t *testing.T) {
	got := OpenPaths([]byte("p1\nfcwd\nn/\np77\nfcwd\nn/private/tmp/claude-501/x/y\n"))
	if !slices.Equal(got, []string{"/", "/private/tmp/claude-501/x/y"}) {
		t.Fatal(got)
	}
}

// real gives dir with its links resolved: git prints /private/var where TempDir says /var.
func real(t *testing.T, dir string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func sorted(s []string) []string { s = slices.Clone(s); slices.Sort(s); return s }
