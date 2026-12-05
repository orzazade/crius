package tidy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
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
		var found, leftovers []string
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
			if p != root && strings.Contains(d.Name(), asideMark) {
				leftovers = append(leftovers, p)
				return filepath.SkipDir
			}
			if p != root && isRustTarget(p) {
				found = append(found, p)
				return filepath.SkipDir
			}
			return nil
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, dir := range leftovers {
			last, err := newest(dir, 4)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if now.Sub(last) < idle || inside(dir, open) {
				r.Held = append(r.Held, Held{dir, "a folder tidy moved aside, not idle yet or in use"})
				continue
			}
			n, _ := size(dir)
			if !dry {
				if err := removeAll(dir); err != nil {
					errs = append(errs, err)
					continue
				}
			}
			r.Removed = append(r.Removed, dir)
			r.Bytes += n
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
			// started since waits instead of losing its folder mid-build.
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
			if dry {
				unlock()
			} else {
				why, err := removeAside(dir, last, unlock)
				if err != nil {
					errs = append(errs, err)
					continue
				}
				if why != "" {
					r.Held = append(r.Held, Held{dir, why})
					continue
				}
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
	locks, err := lockFiles(dir)
	if err != nil {
		return func() {}, "", err
	}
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
	return unlock, "", nil
}

// lockFiles lists <dir>/*/.cargo-lock and <dir>/*/*/.cargo-lock by reading the folders (not filepath.Glob, which
// a [ or * in a folder name would turn into a pattern).
func lockFiles(dir string) ([]string, error) {
	var out []string
	one, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, a := range one {
		if !a.IsDir() {
			continue
		}
		pa := filepath.Join(dir, a.Name())
		if fi, err := os.Lstat(filepath.Join(pa, ".cargo-lock")); err == nil && fi.Mode().IsRegular() {
			out = append(out, filepath.Join(pa, ".cargo-lock"))
		}
		two, err := os.ReadDir(pa)
		if err != nil {
			continue
		}
		for _, b := range two {
			l := filepath.Join(pa, b.Name(), ".cargo-lock")
			if fi, err := os.Lstat(l); b.IsDir() && err == nil && fi.Mode().IsRegular() {
				out = append(out, l)
			}
		}
	}
	return out, nil
}

// asideMark is in the name of a build folder tidy moved aside to delete. One left by a run that died midway (it may
// have lost cargo's marker files already) is removed by the next run once idle.
const asideMark = ".tidy-aside-"

// afterAside, when set (tests), runs after a build folder is moved aside and its locks let go: where a build that
// waited, or a new one, could start.
var afterAside func(aside string)

// removeAside moves dir aside (same parent, so a plain rename) while its cargo locks are held, then lets them go and
// checks the moved folder again: every lock free (a build that began meanwhile, even in a new profile, holds one) and
// nothing newer than last. Only then is it deleted. A failed check moves the folder back and gives the reason; a
// build that starts after the move finds no folder and makes a fresh one, which is what a cleaned folder means.
func removeAside(dir string, last time.Time, unlock func()) (held string, err error) {
	aside := fmt.Sprintf("%s%s%d", dir, asideMark, time.Now().UnixNano())
	if err := os.Rename(dir, aside); err != nil {
		unlock()
		return "", err
	}
	unlock() // a build that waited for a lock takes it now
	if afterAside != nil {
		afterAside(aside)
	}
	putBack := func(why string) (string, error) {
		if _, err := os.Lstat(dir); err == nil {
			return "", fmt.Errorf("%s: %s, and a new %s was made meanwhile; left the old one at %s", dir, why, dir, aside)
		}
		if err := os.Rename(aside, dir); err != nil {
			return "", fmt.Errorf("%s: %s, and moving it back failed: %w", dir, why, err)
		}
		return why, nil
	}
	unlock2, busy, err := cargoLocks(aside)
	if err != nil {
		return putBack("its locks could not be checked again: " + err.Error())
	}
	if busy != "" {
		return putBack("a cargo build took " + filepath.Base(filepath.Dir(busy)) + "/.cargo-lock while tidy worked")
	}
	now, err := newest(aside, 4)
	if err != nil {
		unlock2()
		why, perr := putBack("it could not be read again")
		if perr != nil {
			return "", perr
		}
		return "", fmt.Errorf("%s: %s: %w", dir, why, err)
	}
	if now.After(last) {
		unlock2()
		return putBack("it changed while tidy worked")
	}
	err = removeAll(aside)
	unlock2()
	return "", err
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

// UnusedImages reads one line per image, "<id> <last tag time> <tags as JSON>" as Docker 29 prints
// docker image inspect --format '{{.Id}} {{.Metadata.LastTagTime}} {{json .RepoTags}}' (the time in RFC 3339), and
// gives the tags of the images no container uses (used: the image ids of all containers, running or not) that were
// last pulled or tagged more than age ago and that a registry can give back: only names that start with a registry
// host (ghcr.io/..., mcr.microsoft.com/...). A short name (redis, qebz:local) is kept, because with the containerd image
// store an image built on this Mac looks like a pulled one (both have RepoDigests). An image with no tag time (zero) or
// no tag is kept; a tag with @digest is the same image under another name. A line it cannot read is an error.
func UnusedImages(inspect []byte, used []string, now time.Time, age time.Duration) ([]ImageTag, error) {
	var out []ImageTag
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(inspect)), "\n") {
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 3 || !strings.HasPrefix(f[0], "sha256:") {
			return nil, fmt.Errorf("docker image line %q", line)
		}
		at, err := time.Parse(time.RFC3339Nano, f[1])
		if err != nil {
			return nil, fmt.Errorf("docker image line %q: %w", line, err)
		}
		var tags []string
		if err := json.Unmarshal([]byte(strings.Join(f[2:], " ")), &tags); err != nil {
			return nil, fmt.Errorf("docker image line %q: %w", line, err)
		}
		if seen[f[0]] || at.Year() < 2000 || slices.Contains(used, f[0]) || now.Sub(at) < age {
			continue
		}
		seen[f[0]] = true
		for _, t := range tags {
			if !strings.Contains(t, "@") && fromRegistry(t) {
				out = append(out, ImageTag{t, f[0]})
			}
		}
	}
	return out, nil
}

// ImageTag is one tag of a local image and that image's id (its digest on the containerd store).
type ImageTag struct{ Tag, ID string }

// fromRegistry says whether an image name starts with a registry host other than this Mac: the part before the first
// "/" holds a "." (ghcr.io, mcr.microsoft.com) and is not this Mac or the local network (localhost, an IP address,
// *.internal, *.local).
func fromRegistry(name string) bool {
	host, _, ok := strings.Cut(name, "/")
	h, _, _ := strings.Cut(host, ":")
	if !ok || !strings.Contains(h, ".") || h == "localhost" || strings.HasSuffix(h, ".internal") || strings.HasSuffix(h, ".local") {
		return false
	}
	return net.ParseIP(h) == nil // an address (127.0.0.1:5000) is a registry on this Mac or this network
}
