package tidy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

// RustTargets finds Rust build folders under the roots and removes each one with no change for idle and no open file.
// A build folder is found by what cargo writes into every one (CACHEDIR.TAG and .rustc_info.json), not by its name, so
// a CARGO_TARGET_DIR with another name counts and an ordinary folder called "target" does not. Its last change is the
// newest time on anything up to four levels inside (cargo's fingerprints sit at target/<profile>/.fingerprint/<crate>/).
// The search does not go into node_modules, .git or a build folder it found. A root that cannot be read is an error.
func RustTargets(roots []string, now time.Time, idle time.Duration, open []string, dry bool) (ScratchResult, error) {
	var r ScratchResult
	var errs []error
	for _, root := range roots {
		if _, err := os.Stat(root); err != nil {
			errs = append(errs, err)
			continue
		}
		var found []string
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if p == root {
					return err
				}
				return nil // a folder inside we may not read (another tool's) is not ours to judge
			}
			if !d.IsDir() {
				return nil
			}
			if n := d.Name(); n == "node_modules" || n == ".git" {
				return filepath.SkipDir
			}
			if isRustTarget(p) {
				found = append(found, p)
				return filepath.SkipDir
			}
			return nil
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, dir := range found {
			last, err := newest(dir, 4)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if now.Sub(last) < idle {
				r.Kept++
				continue
			}
			if inside(dir, open) {
				r.Held = append(r.Held, Held{dir, "a process has a file open in it"})
				continue
			}
			if p := holdsWork(dir); p != "" {
				r.Held = append(r.Held, Held{dir, "it holds " + p + ", which cargo does not write"})
				continue
			}
			// The open-file list is minutes old by now: take every cargo build lock in the folder, so a build that
			// started since waits for the removal (and then builds afresh) instead of losing its folder mid-build.
			unlock, busy, err := cargoLocks(dir)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if busy != "" {
				r.Held = append(r.Held, Held{dir, "a cargo build holds " + busy})
				continue
			}
			n, _ := size(dir)
			if !dry {
				err = removeAll(dir)
			}
			unlock()
			if err != nil {
				errs = append(errs, err)
				continue
			}
			r.Removed = append(r.Removed, dir)
			r.Bytes += n
		}
	}
	return r, errors.Join(errs...)
}

// holdsWork gives the first .git or Cargo.toml up to three levels inside a build folder: a sign that someone keeps
// work there (a checkout made inside a CARGO_TARGET_DIR), which a build-output sweep must not remove.
func holdsWork(dir string) string {
	var hit string
	base := strings.Count(dir, string(filepath.Separator))
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			hit = p + " (unreadable, so it may hold work)"
			return filepath.SkipAll
		}
		if n := d.Name(); p != dir && (n == ".git" || n == "Cargo.toml") {
			hit = p
			return filepath.SkipAll
		}
		if d.IsDir() && strings.Count(p, string(filepath.Separator))-base >= 3 {
			return filepath.SkipDir
		}
		return nil
	})
	return hit
}

// cargoLocks takes, without waiting, every .cargo-lock up to three levels inside dir (cargo keeps one per profile:
// <dir>/<profile>/.cargo-lock or <dir>/<triple>/<profile>/.cargo-lock and holds it for the whole build). busy names a
// lock a build holds; then nothing is held. unlock releases what was taken.
func cargoLocks(dir string) (unlock func(), busy string, err error) {
	var files []*os.File
	unlock = func() {
		for _, f := range files {
			syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			f.Close()
		}
	}
	for _, pat := range []string{"*/.cargo-lock", "*/*/.cargo-lock"} {
		locks, _ := filepath.Glob(filepath.Join(dir, pat))
		for _, l := range locks {
			f, err := os.OpenFile(l, os.O_RDWR, 0)
			if err != nil {
				unlock()
				return func() {}, "", err
			}
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				f.Close()
				unlock()
				if errors.Is(err, syscall.EWOULDBLOCK) {
					return func() {}, l, nil
				}
				return func() {}, "", fmt.Errorf("lock %s: %w", l, err)
			}
			files = append(files, f)
		}
	}
	return unlock, "", nil
}

func isRustTarget(dir string) bool {
	for _, f := range []string{"CACHEDIR.TAG", ".rustc_info.json"} {
		if fi, err := os.Stat(filepath.Join(dir, f)); err != nil || !fi.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// newest gives the newest change time of dir and of everything up to depth levels below it.
func newest(dir string, depth int) (time.Time, error) {
	var last time.Time
	base := strings.Count(dir, string(filepath.Separator))
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		fi, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if fi.ModTime().After(last) {
			last = fi.ModTime()
		}
		if d.IsDir() && strings.Count(p, string(filepath.Separator))-base >= depth {
			return filepath.SkipDir
		}
		return nil
	})
	return last, err
}

// Stale removes each entry matching pattern (a filepath.Glob pattern) whose newest change, counting the entry and
// what is directly inside it, is older than age and that has no open file. A bad pattern is an error; no match is not.
func Stale(pattern string, now time.Time, age time.Duration, open []string, dry bool) (ScratchResult, error) {
	var r ScratchResult
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return r, err
	}
	var errs []error
	for _, p := range matches {
		last, err := newest(p, 1)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if now.Sub(last) < age {
			r.Kept++
			continue
		}
		if inside(p, open) {
			r.Held = append(r.Held, Held{p, "a process has a file open in it"})
			continue
		}
		n, _ := size(p)
		if !dry {
			if err := removeAll(p); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		r.Removed = append(r.Removed, p)
		r.Bytes += n
	}
	return r, errors.Join(errs...)
}

// OldBinaries removes the rollback copies of the tools in dir (files named <tool>.prev or <tool>.prev-<label>) except
// the keep newest of each tool. The tools themselves are never touched.
func OldBinaries(dir string, keep int, dry bool) (ScratchResult, error) {
	var r ScratchResult
	entries, err := os.ReadDir(dir)
	if err != nil {
		return r, err
	}
	type copy struct {
		path string
		at   time.Time
		size int64
	}
	byTool := map[string][]copy{}
	for _, e := range entries {
		name := e.Name()
		i := strings.Index(name, ".prev")
		if i <= 0 || !e.Type().IsRegular() {
			continue
		}
		if rest := name[i+len(".prev"):]; rest != "" && !strings.HasPrefix(rest, "-") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			return r, err
		}
		tool := name[:i]
		byTool[tool] = append(byTool[tool], copy{filepath.Join(dir, name), fi.ModTime(), fi.Size()})
	}
	var errs []error
	for _, cs := range byTool {
		sort.Slice(cs, func(a, b int) bool { return cs[a].at.After(cs[b].at) })
		r.Kept += min(keep, len(cs))
		for _, c := range cs[min(keep, len(cs)):] {
			if !dry {
				if err := os.Remove(c.path); err != nil {
					errs = append(errs, err)
					continue
				}
			}
			r.Removed = append(r.Removed, c.path)
			r.Bytes += c.size
		}
	}
	slices.Sort(r.Removed)
	return r, errors.Join(errs...)
}

// UnusedImages reads one line per image, "<id> <last tag time> <tags as JSON>" (from docker image inspect --format
// '{{.Id}} {{.Metadata.LastTagTime}} {{json .RepoTags}}'), and gives the tags of the images no container uses (used
// holds the image ids of all containers, running or not) that were last pulled or tagged more than age ago. An image
// with no tag time (zero) or no tag is kept. A line it cannot read is an error: then nothing should be removed.
func UnusedImages(inspect []byte, used []string, now time.Time, age time.Duration) ([]string, error) {
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(inspect)), "\n") {
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 6 || !strings.HasPrefix(f[0], "sha256:") {
			return nil, fmt.Errorf("docker image line %q", line)
		}
		at, err := time.Parse("2006-01-02 15:04:05.999999999 -0700 MST", strings.Join(f[1:5], " "))
		if err != nil {
			return nil, fmt.Errorf("docker image line %q: %w", line, err)
		}
		tags := strings.Trim(strings.Join(f[5:], ""), "[]")
		if tags == "null" {
			tags = ""
		}
		if at.Year() < 2000 || tags == "" || slices.Contains(used, f[0]) || now.Sub(at) < age {
			continue
		}
		for _, t := range strings.Split(tags, ",") {
			out = append(out, strings.Trim(t, `"`))
		}
	}
	return out, nil
}
