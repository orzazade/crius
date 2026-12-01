package tidy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// sessionID is how Claude Code names a session folder; project folders are the project path with / turned to -.
var sessionID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Held is a session folder the sweep left although it was idle, and why.
type Held struct{ Path, Why string }

// ScratchResult is what one scratchpad sweep did: the session folders it removed (or, in a dry run, would remove),
// the idle ones it held (and why), how many it kept because they changed within the idle time, and the bytes the
// removed ones held.
type ScratchResult struct {
	Removed []string
	Held    []Held
	Kept    int
	Bytes   int64
}

// Scratchpads sweeps Claude Code's session folders, root/<project>/<session> (root is /private/tmp/claude-<uid>).
// Claude Code makes one per session and never removes it; test runs, clones and worktrees made there stay until a
// reboot (owner 11-30: "all of these sessions tests fill and never clean up"; 9.8 GB that day). A session folder in
// which nothing changed for idle is removed, unless a process has a file or its working folder in it (open), or a git
// repo in it holds work a removal would lose (see work). Those stay and are named in Held. A clean linked worktree
// of a repo outside the folder is removed with `git worktree remove`, so that repo forgets it. dry removes nothing and
// lists what it would remove. A folder it cannot read or remove is an error naming it; the others go on.
//
// Only Claude Code's own folders are swept: a project folder whose name starts with "-" and a session folder named
// by a session id. Folders agents made there by hand (a clone in root itself) are never touched (review 2 P1).
// lastTurn gives the time a session's transcript last changed (zero when none is found): a session still talking
// keeps its folder even when the folder itself is quiet (review 2 P2).
func Scratchpads(root string, now time.Time, idle time.Duration, open []string, lastTurn func(project, session string) time.Time, dry bool) (ScratchResult, error) {
	var r ScratchResult
	projects, err := os.ReadDir(root)
	if err != nil {
		return r, err
	}
	var errs []error
	for _, p := range projects {
		if !p.IsDir() || !strings.HasPrefix(p.Name(), "-") {
			continue
		}
		sessions, err := os.ReadDir(filepath.Join(root, p.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, s := range sessions {
			if !s.IsDir() || !sessionID.MatchString(s.Name()) {
				continue
			}
			dir := filepath.Join(root, p.Name(), s.Name())
			if inside(dir, open) {
				r.Held = append(r.Held, Held{dir, "a process works in it"})
				continue
			}
			newest, repos, mount, err := scan(dir)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if t := lastTurn(p.Name(), s.Name()); t.After(newest) {
				newest = t
			}
			if newest.IsZero() || now.Sub(newest) <= idle {
				r.Kept++
				continue
			}
			if mount != "" {
				r.Held = append(r.Held, Held{dir, "a mounted volume in " + mount})
				continue
			}
			if top, err := gitOut(dir, "rev-parse", "--show-toplevel"); err == nil && top != "" {
				r.Held = append(r.Held, Held{dir, "it is inside the git work tree " + top})
				continue
			}
			linked, why := work(dir, repos)
			if why != "" {
				r.Held = append(r.Held, Held{dir, why})
				continue
			}
			n, err := size(dir)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if dry {
				r.Removed = append(r.Removed, dir)
				r.Bytes += n
				continue
			}
			// Look once more just before removing: a session may have come back during the checks.
			again, _, _, err := scan(dir)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if t := lastTurn(p.Name(), s.Name()); t.After(again) {
				again = t
			}
			if !again.Equal(newest) {
				r.Kept++
				continue
			}
			for _, c := range linked {
				if err == nil {
					err = gitRun(c, "worktree", "remove", c)
				}
			}
			if err == nil {
				err = removeAll(dir)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", dir, err))
				continue
			}
			r.Removed = append(r.Removed, dir)
			r.Bytes += n
		}
	}
	return r, errors.Join(errs...)
}

// removeAll removes dir; when that fails on folders made read-only (a Go module cache does that), it makes the
// folders writable and tries once more. It never follows a link out of dir.
func removeAll(dir string) error {
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(p, 0o700)
		} else if err != nil && d != nil && d.IsDir() {
			os.Chmod(p, 0o700) // unreadable: open it and let the walk go on below
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// inside says whether any of the paths is dir or below it.
func inside(dir string, paths []string) bool {
	for _, p := range paths {
		if p == dir || strings.HasPrefix(p, dir+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// repo is a git repo found in a session folder: a work tree (a folder with a .git entry) or a bare repo.
type repo struct {
	path string
	bare bool
}

// scan gives the newest change time of anything in dir, the git repos in it, and the first folder in it that is on
// another volume (a mounted disk image: removing would empty it). It does not look inside .git: fetches and gc change
// it without the session's work changing; a repo's own state is judged by work.
func scan(dir string) (time.Time, []repo, string, error) {
	var newest time.Time
	var repos []repo
	var mount string
	var dev uint64 // st.Dev is int32 on darwin and uint64 on linux
	seenDev := false
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}
		fi, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
		if !d.IsDir() {
			return nil
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			if !seenDev {
				dev, seenDev = uint64(st.Dev), true
			} else if uint64(st.Dev) != dev {
				if mount == "" {
					mount = p
				}
				return fs.SkipDir
			}
		}
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			repos = append(repos, repo{path: p})
		} else if isBare(p) {
			repos = append(repos, repo{path: p, bare: true})
			return fs.SkipDir
		}
		return nil
	})
	return newest, repos, mount, err
}

// isBare says whether p has the layout of a bare git repo: a HEAD file and objects and refs folders.
func isBare(p string) bool {
	for name, dir := range map[string]bool{"HEAD": false, "objects": true, "refs": true} {
		fi, err := os.Lstat(filepath.Join(p, name))
		if err != nil || fi.IsDir() != dir {
			return false
		}
	}
	return true
}

// work checks the repos in a session folder dir. It gives the linked worktrees of repos outside dir (to remove with
// git) and "" when nothing would be lost, or the reason to keep the folder:
//   - a bare repo (it may be a remote the clones beside it pushed to);
//   - uncommitted or untracked files in a work tree;
//   - a HEAD that no branch, tag or remote ref holds;
//   - for a repo whose git data lies in dir (a clone, a submodule): a commit under any ref (branches, refs/wip, tags,
//     stash) that no remote has, or a linked worktree of it outside dir.
//
// A git command that fails is a reason to keep: a look that failed is not a clean repo.
func work(dir string, repos []repo) ([]string, string) {
	var linked []string
	for _, rp := range repos {
		c := rp.path
		if rp.bare {
			return nil, "a bare repo in " + c
		}
		out, err := gitOut(c, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
		if err != nil {
			return nil, fmt.Sprintf("git status failed in %s: %v", c, err)
		}
		if out != "" {
			return nil, "uncommitted work in " + c
		}
		dirs, err := gitOut(c, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
		gd := strings.Split(dirs, "\n")
		if err != nil || len(gd) != 2 {
			return nil, fmt.Sprintf("git rev-parse failed in %s: %v", c, err)
		}
		if head, err := gitOut(c, "rev-parse", "--verify", "-q", "HEAD"); err == nil && head != "" {
			refs, err := gitOut(c, "for-each-ref", "--count=1", "--contains", head, "refs/heads", "refs/remotes", "refs/tags")
			if err != nil {
				return nil, fmt.Sprintf("git for-each-ref failed in %s: %v", c, err)
			}
			if refs == "" {
				return nil, "commits on no branch in " + c
			}
		}
		common := gd[1]
		if inside(dir, []string{common}) { // its git data goes with the folder
			ahead, err := gitOut(c, "rev-list", "-n1", "--all", "--not", "--remotes")
			if err != nil {
				return nil, fmt.Sprintf("git rev-list failed in %s: %v", c, err)
			}
			if ahead != "" {
				return nil, "commits no remote has in " + c
			}
			wts, err := gitOut(c, "worktree", "list", "--porcelain")
			if err != nil {
				return nil, fmt.Sprintf("git worktree list failed in %s: %v", c, err)
			}
			for _, line := range strings.Split(wts, "\n") {
				if w, ok := strings.CutPrefix(line, "worktree "); ok && !inside(dir, []string{w}) {
					return nil, "a worktree of " + c + " lives outside it: " + w
				}
			}
			continue
		}
		if gd[0] == common || !strings.HasPrefix(gd[0], common+"/worktrees/") {
			return nil, "a checkout of a repo outside the folder that is not a linked worktree: " + c
		}
		linked = append(linked, c)
	}
	return linked, ""
}

func gitOut(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
	}
	return strings.TrimSpace(string(out)), err
}

func gitRun(dir string, args ...string) error {
	_, err := gitOut(dir, args...)
	return err
}

// OpenPaths reads `lsof -Fn` output (p<pid>, f<fd> and n<name> lines) and gives the names: every file and working
// folder a process has open.
func OpenPaths(b []byte) []string {
	var paths []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "n") {
			paths = append(paths, line[1:])
		}
	}
	return paths
}
