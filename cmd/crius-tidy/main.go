// crius-tidy: the daily disk cleanup (see internal/tidy). launchd runs it at 04:30. Each run writes one line to
// logs/tidy.log with how many copies it removed and kept, what they held and the free space the disk gained; a failure
// also goes to Crius's bus as an ALERT line. It removes Chrome's code_sign_clone copies and the Claude Code session
// scratchpads idle for three days, and runs the disk rules (diskRules: idle Rust build folders, Codex marketplace
// backups, stale context-mode indexes, old rollback binaries) and the Docker image rule (dockerImages). crius-tidy
// -dry-run lists what it would remove and removes nothing.
//
// crius-tidy -history (launchd, hourly) appends one line to state/crius/disk-history.tsv: the time, free GB and the
// five biggest watched folders with their growth since the last line, so "where did the space go" has an answer.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/orzazade/crius/internal/tidy"
	"github.com/orzazade/crius/internal/watchdog"
)

// chromeClones is where Chrome leaves its copies: the per-user X folder macOS keeps beside the temp folder.
const chromeClones = "/private/var/folders/*/*/X/com.google.Chrome.code_sign_clone"

func main() {
	home := os.Getenv("CRIUS_HOME")
	if home == "" {
		u, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintln(os.Stderr, "crius-tidy:", err)
			os.Exit(1)
		}
		home = filepath.Join(u, ".crius")
	}
	user, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "crius-tidy:", err)
		os.Exit(1)
	}
	scratch := fmt.Sprintf("/private/tmp/claude-%d", os.Getuid())
	if len(os.Args) == 2 && os.Args[1] == "-history" {
		os.Exit(history(home, watched(user, scratch), time.Now(), os.Stdout))
	}
	dry := len(os.Args) == 2 && os.Args[1] == "-dry-run"
	if len(os.Args) > 1 && !dry {
		fmt.Fprintln(os.Stderr, "usage: crius-tidy [-history | -dry-run]")
		os.Exit(2)
	}
	// Every file and working folder the owner's processes have open, not only working folders: a session's own
	// working folder is its project, and a server may run a binary from a scratchpad (review P2).
	lsof := exec.Command("lsof", "-Fn", "-u", strconv.Itoa(os.Getuid()))
	lsof2 := exec.Command("lsof", "-Fn", "-u", strconv.Itoa(os.Getuid()))
	if dry {
		rc := runScratch(home, scratch, time.Now(), lsof.Output, true, os.Stdout)
		if drc := runDisk(home, diskRules(home, user, scratch), time.Now(), lsof2.Output, dockerCLI, true, os.Stdout); drc != 0 {
			rc = drc
		}
		os.Exit(rc)
	}
	ps := exec.Command("ps", "-axww", "-o", "lstart=,args=")
	ps.Env = append(os.Environ(), "LC_ALL=C")
	rc := run(home, chromeClones, time.Now(), ps.Output, os.Stdout)
	if src := runScratch(home, scratch, time.Now(), lsof.Output, false, os.Stdout); src != 0 {
		rc = src
	}
	if drc := runDisk(home, diskRules(home, user, scratch), time.Now(), lsof2.Output, dockerCLI, false, os.Stdout); drc != 0 {
		rc = drc
	}
	os.Exit(rc)
}

// diskRule is one kind of build output or leftover that refills the disk (home-cleanup 2026-12-06: Rust build folders
// held 35 GB, Codex's marketplace backups 3 GB, rollback binaries 1.4 GB, context-mode indexes 4 GB).
type diskRule struct {
	name string
	run  func(now time.Time, open []string, dry bool) (tidy.ScratchResult, error)
}

func diskRules(home, user, scratch string) []diskRule {
	return []diskRule{
		{"rust build folders idle 72 h", func(now time.Time, open []string, dry bool) (tidy.ScratchResult, error) {
			return tidy.RustTargets([]string{filepath.Join(user, "Projects"), filepath.Join(user, ".t3", "worktrees"), scratch},
				now, 72*time.Hour, open, dry)
		}},
		{"codex marketplace backups older than 72 h", func(now time.Time, open []string, dry bool) (tidy.ScratchResult, error) {
			return tidy.Stale(filepath.Join(user, ".codex", ".tmp", "marketplaces", "marketplace-backup-*"), now, 72*time.Hour, open, dry)
		}},
		{"context-mode project indexes unused 30 days", func(now time.Time, open []string, dry bool) (tidy.ScratchResult, error) {
			return tidy.Stale(filepath.Join(user, ".context-mode", "projects", "*"), now, 30*24*time.Hour, open, dry)
		}},
		{"crius rollback binaries beyond the newest 2 per tool", func(_ time.Time, _ []string, dry bool) (tidy.ScratchResult, error) {
			return tidy.OldBinaries(filepath.Join(home, "bin"), 2, dry)
		}},
	}
}

// runDisk runs each rule and writes one line per rule; a failed rule goes to the bus as an ALERT. lsof is read as in
// runScratch: no open-file list means no rule removes anything. docker, when not nil, removes the images no container
// uses that were pulled or tagged more than 30 days ago from a registry that still has them; a dry run only lists them.
func runDisk(home string, rules []diskRule, now time.Time, lsof func() ([]byte, error), docker func(args ...string) ([]byte, error), dry bool, out io.Writer) int {
	stamp := now.Format(time.RFC3339)
	b, err := lsof()
	if len(b) == 0 {
		return alert(home, now, out, fmt.Errorf("lsof: %v; no disk rule ran", err))
	}
	open := tidy.OpenPaths(b)
	rc := 0
	for _, rule := range rules {
		before, _ := free(home)
		r, err := rule.run(now, open, dry)
		after, _ := free(home)
		verb := "removed"
		if dry {
			verb = "dry run, would remove"
		}
		fmt.Fprintf(out, "%s %s: %s %d, held %d, kept %d, they held %.1f GB, disk free %+.1f GB\n", stamp, rule.name, verb,
			len(r.Removed), len(r.Held), r.Kept, float64(r.Bytes)/1e9, float64(after-before)/1e9)
		for _, p := range r.Removed {
			fmt.Fprintf(out, "%s %s: %s %s\n", stamp, rule.name, verb, p)
		}
		if err != nil {
			rc = alert(home, now, out, fmt.Errorf("%s: %w", rule.name, err))
		}
	}
	if docker == nil { // tests of the file rules alone
		return rc
	}
	if drc := dockerImages(docker, now, dry, out); drc != nil {
		rc = alert(home, now, out, drc)
	}
	return rc
}

// dockerBin is Docker Desktop's command line. launchd gives jobs PATH=/usr/bin:/bin:/usr/sbin:/sbin, which does not
// hold it, so it is named in full (review P2: a bare "docker" was never found and the rule skipped itself every night).
const dockerBin = "/usr/local/bin/docker"

// dockerCLI runs the docker command line.
func dockerCLI(args ...string) ([]byte, error) { return runLimited(2*time.Minute, dockerBin, args...) }

// runLimited runs a command and stops it after d: a wedged Docker Desktop would otherwise hang the nightly job, and
// launchd starts no new run while one hangs (review P2). A stop is an error naming the time limit.
func runLimited(d time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	b, err := exec.CommandContext(ctx, name, args...).Output()
	if ctx.Err() == context.DeadlineExceeded {
		return b, fmt.Errorf("%s %s timed out after %v", name, strings.Join(args, " "), d)
	}
	return b, err
}

// dockerImages removes, by tag and without force, the images no container uses that were last pulled or tagged more
// than 30 days ago; volumes are never touched. Docker not running is said in the log and is not a failure.
func dockerImages(docker func(args ...string) ([]byte, error), now time.Time, dry bool, out io.Writer) error {
	stamp := now.Format(time.RFC3339)
	if _, err := docker("info", "--format", "{{.ServerVersion}}"); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return fmt.Errorf("docker images: the docker command did not run: %w", err)
		}
		fmt.Fprintf(out, "%s docker images: docker is not running, skipped\n", stamp)
		return nil
	}
	ids, err := docker("ps", "-aq", "--no-trunc")
	if err != nil {
		return fmt.Errorf("docker ps: %w", err)
	}
	var used []string
	for _, c := range strings.Fields(string(ids)) {
		b, err := docker("inspect", "--format", "{{.Image}}", c)
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			continue // the container ended between ps and inspect (agents start and stop test containers all day)
		}
		if err != nil {
			return fmt.Errorf("docker inspect container %s: %w", c, err)
		}
		used = append(used, strings.Fields(string(b))...)
	}
	imgs, err := docker("image", "ls", "-q", "--no-trunc")
	if err != nil {
		return fmt.Errorf("docker image ls: %w", err)
	}
	imageIDs := strings.Fields(string(imgs))
	slices.Sort(imageIDs)
	imageIDs = slices.Compact(imageIDs) // the containerd store lists an image once per platform
	if len(imageIDs) == 0 {
		return nil
	}
	b, err := docker(append([]string{"image", "inspect", "--format", "{{.Id}} {{.Metadata.LastTagTime}} {{json .RepoTags}}"},
		imageIDs...)...)
	if err != nil {
		return fmt.Errorf("docker image inspect: %w", err)
	}
	tags, err := tidy.UnusedImages(b, used, now, 30*24*time.Hour)
	if err != nil {
		return err
	}
	// The name says which registry a tag belongs to, not that the image is there: a build tagged ghcr.io/... whose push
	// failed, or a tag rebuilt here after CI pushed another, exists only on this Mac. Ask the registry for the tag's
	// digest; remove only when it is this image's id. No answer (not there, no access) or another digest keeps it.
	var gone, kept, failed []string
	for _, t := range tags {
		b, err := docker("buildx", "imagetools", "inspect", "--format", "{{json .Manifest.Digest}}", t.Tag)
		if err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				return fmt.Errorf("docker buildx imagetools inspect %s: %w", t.Tag, err)
			}
			kept = append(kept, t.Tag)
			continue
		}
		if strings.Trim(strings.TrimSpace(string(b)), `"`) != t.ID {
			kept = append(kept, t.Tag)
			continue
		}
		if dry {
			gone = append(gone, t.Tag)
			continue
		}
		if _, err := docker("rmi", t.Tag); err != nil {
			failed = append(failed, t.Tag)
			continue
		}
		gone = append(gone, t.Tag)
	}
	verb := "removed"
	if dry {
		verb = "dry run, would remove"
	}
	fmt.Fprintf(out, "%s docker registry images no container uses, pulled over 30 days ago: %s %d: %s; kept %d the registry does not give back as the same image: %s\n",
		stamp, verb, len(gone), strings.Join(gone, " "), len(kept), strings.Join(kept, " "))
	if len(failed) > 0 {
		return fmt.Errorf("docker rmi failed for %s", strings.Join(failed, " "))
	}
	return nil
}

// alert writes the failure on out and posts it on Crius's bus; it gives the exit code 1.
func alert(home string, now time.Time, out io.Writer, err error) int {
	stamp := now.Format(time.RFC3339)
	fmt.Fprintf(out, "%s crius-tidy: %v\n", stamp, err)
	if perr := watchdog.Post(home, now, "crius-tidy: a disk rule failed: "+err.Error()); perr != nil {
		fmt.Fprintf(out, "%s crius-tidy: the ALERT line was not posted: %v\n", stamp, perr)
	}
	return 1
}

// scratchIdle is how long a session scratchpad stays after its last change.
const scratchIdle = 72 * time.Hour

// runScratch sweeps the session scratchpads under root (see tidy.Scratchpads) and says what it did on out: one line,
// then one line per idle folder it held (and, in a dry run, per folder it would remove). lsof lists the files the
// processes have open; if it fails nothing is removed. lsof exits 1 when it could not read some process, with output
// for the others: output with that exit is used, an empty one is the failure.
func runScratch(home, root string, now time.Time, lsof func() ([]byte, error), dry bool, out io.Writer) int {
	stamp := now.Format(time.RFC3339)
	var r tidy.ScratchResult
	b, err := lsof()
	if len(b) > 0 {
		err = nil
	}
	before, ferr := free(root)
	if err != nil {
		err = fmt.Errorf("lsof: %w", err)
	} else if ferr != nil {
		err = ferr
	} else {
		r, err = tidy.Scratchpads(root, now, scratchIdle, tidy.OpenPaths(b), lastTurn(os.Getenv("HOME")), dry)
	}
	after, _ := free(root)
	verb := "removed"
	if dry {
		verb = "dry run, would remove"
		for _, d := range r.Removed {
			fmt.Fprintf(out, "%s scratchpads: would remove %s\n", stamp, d)
		}
	}
	fmt.Fprintf(out, "%s scratchpads: %s %d, held %d, kept %d changed within 72 h, they held %.1f GB, disk free %+.1f GB\n", stamp,
		verb, len(r.Removed), len(r.Held), r.Kept, float64(r.Bytes)/1e9, float64(after-before)/1e9)
	for _, h := range r.Held {
		fmt.Fprintf(out, "%s scratchpads: held %s: %s\n", stamp, h.Path, h.Why)
	}
	if err == nil {
		return 0
	}
	fmt.Fprintf(out, "%s crius-tidy: %v\n", stamp, err)
	if perr := watchdog.Post(home, now, "crius-tidy: the scratchpad cleanup failed: "+err.Error()); perr != nil {
		fmt.Fprintf(out, "%s crius-tidy: the ALERT line was not posted: %v\n", stamp, perr)
	}
	return 1
}

// lastTurn finds a session's transcript under each Claude config folder (~/.claude*/projects/<project>/<session>.jsonl)
// and gives the newest change time. T3 keeps its own threads elsewhere; those sessions rely on the folder's own times.
func lastTurn(user string) func(project, session string) time.Time {
	return func(project, session string) time.Time {
		var newest time.Time
		m, _ := filepath.Glob(filepath.Join(user, ".claude*", "projects", project, session+".jsonl"))
		for _, p := range m {
			if fi, err := os.Stat(p); err == nil && fi.ModTime().After(newest) {
				newest = fi.ModTime()
			}
		}
		return newest
	}
}

// watched lists the folders the hourly history measures: where sessions, tests and teams put things (11-30 survey).
// One du-style walk of these took 100 s on 11-30; launchd runs it at low priority. Other apps' data (Library/Containers,
// Mobile Documents) is left out: reading it from a background job can raise a macOS privacy prompt on the owner's
// screen (review P2); Docker's disk shows in the free column. A path reached twice through a link counts once.
func watched(user, scratch string) []string {
	var paths []string
	seen := map[string]bool{}
	globs := []string{"Projects/*/*", ".t3/*", ".crius/*", "Library/Developer/*", "Library/Caches", "Library/pnpm",
		".nuget", ".claude*/projects", ".context-mode", ".cmuxterm", ".codex", ".cache", ".npm"}
	for _, g := range append(globs, filepath.Join(scratch, "*")) {
		if !filepath.IsAbs(g) {
			g = filepath.Join(user, g)
		}
		m, _ := filepath.Glob(g)
		for _, p := range m {
			real, err := filepath.EvalSymlinks(p)
			if err != nil || seen[real] {
				continue
			}
			seen[real] = true
			paths = append(paths, p)
		}
	}
	return paths
}

// history appends one line to state/crius/disk-history.tsv and keeps the sizes it measured in
// disk-history.last.json for the next line's growth column.
func history(home string, paths []string, now time.Time, out io.Writer) int {
	dir := filepath.Join(home, "state", "crius")
	last := filepath.Join(dir, "disk-history.last.json")
	f, err := free(dir)
	if err != nil {
		return historyFailed(home, now, err, out)
	}
	sizes, unread := tidy.Sizes(paths)
	var prev map[string]int64
	if b, err := os.ReadFile(last); err == nil {
		_ = json.Unmarshal(b, &prev) // a bad file only loses one growth column
	}
	line := tidy.HistoryLine(now, f, sizes, prev, unread)
	tsv := filepath.Join(dir, "disk-history.tsv")
	_, statErr := os.Stat(tsv)
	h, err := os.OpenFile(tsv, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		if os.IsNotExist(statErr) {
			_, err = fmt.Fprintln(h, "time\tfree_gb\ttop folders: GB path (growth since the last line; du counts, clones overcount)")
		}
		if err == nil {
			_, err = fmt.Fprintln(h, line)
		}
		if cerr := h.Close(); err == nil {
			err = cerr
		}
	}
	if err == nil {
		b, _ := json.Marshal(sizes)
		tmp := last + ".tmp"
		if err = os.WriteFile(tmp, b, 0o644); err == nil {
			err = os.Rename(tmp, last)
		}
	}
	if err != nil {
		return historyFailed(home, now, err, out)
	}
	return 0
}

// historyFailed says a history run failed in its log and on Crius's bus: a history that stopped is silent otherwise.
func historyFailed(home string, now time.Time, err error, out io.Writer) int {
	fmt.Fprintln(out, "crius-tidy -history:", err)
	if perr := watchdog.Post(home, now, "crius-tidy -history failed: "+err.Error()); perr != nil {
		fmt.Fprintln(out, "crius-tidy -history: the ALERT line was not posted:", perr)
	}
	return 1
}

// run cleans once and says what it did on out. ps lists the processes, for the copies a running Chrome still uses.
func run(home, pattern string, now time.Time, ps func() ([]byte, error), out io.Writer) int {
	stamp := now.Format(time.RFC3339)
	r, err := clean(pattern, now, ps)
	// The copies' blocks may be shared with the app, so what they held is not what the disk got back.
	fmt.Fprintf(out, "%s chrome clones: removed %d, kept %d, they held %.1f GB, disk free %+.1f GB\n", stamp,
		len(r.Removed), r.Kept, float64(r.Bytes)/1e9, float64(r.Freed)/1e9)
	if err == nil {
		return 0
	}
	fmt.Fprintf(out, "%s crius-tidy: %v\n", stamp, err)
	if perr := watchdog.Post(home, now, "crius-tidy: the Chrome clone cleanup failed: "+err.Error()); perr != nil {
		fmt.Fprintf(out, "%s crius-tidy: the ALERT line was not posted: %v\n", stamp, perr)
	}
	return 1
}

type result struct {
	tidy.Result
	Freed int64 // free space after minus before, on the disk that holds the folders
}

func clean(pattern string, now time.Time, ps func() ([]byte, error)) (result, error) {
	var r result
	b, err := ps()
	if err != nil {
		return r, fmt.Errorf("ps: %w", err)
	}
	running, err := tidy.ChromeStarts(b)
	if err != nil {
		return r, err
	}
	before, err := free(pattern)
	if err != nil {
		return r, err
	}
	r.Result, err = tidy.ChromeClones(pattern, now, running)
	after, ferr := free(pattern)
	if ferr != nil && err == nil {
		err = ferr
	}
	r.Freed = after - before
	return r, err
}

// free gives the bytes free on the disk that holds the folders pattern names: its part before any * or ?, or the
// nearest folder above that which exists.
func free(pattern string) (int64, error) {
	dir := pattern
	if i := strings.IndexAny(dir, "*?["); i >= 0 {
		dir = dir[:i]
	}
	dir = filepath.Clean(dir)
	for _, err := os.Stat(dir); err != nil && dir != filepath.Dir(dir); _, err = os.Stat(dir) {
		dir = filepath.Dir(dir)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, fmt.Errorf("free space of %s: %w", dir, err)
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}
