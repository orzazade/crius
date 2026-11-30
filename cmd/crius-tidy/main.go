// crius-tidy: the daily disk cleanup (see internal/tidy). launchd runs it at 04:30. Each run writes one line to
// logs/tidy.log with how many copies it removed and kept, what they held and the free space the disk gained; a failure
// also goes to Crius's bus as an ALERT line. It removes Chrome's code_sign_clone copies and the Claude Code session
// scratchpads idle for three days. crius-tidy -dry-run lists the scratchpads it would remove and removes nothing.
//
// crius-tidy -history (launchd, hourly) appends one line to state/crius/disk-history.tsv: the time, free GB and the
// five biggest watched folders with their growth since the last line, so "where did the space go" has an answer.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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
	if dry {
		os.Exit(runScratch(home, scratch, time.Now(), lsof.Output, true, os.Stdout))
	}
	ps := exec.Command("ps", "-axww", "-o", "lstart=,args=")
	ps.Env = append(os.Environ(), "LC_ALL=C")
	rc := run(home, chromeClones, time.Now(), ps.Output, os.Stdout)
	if src := runScratch(home, scratch, time.Now(), lsof.Output, false, os.Stdout); src != 0 {
		rc = src
	}
	os.Exit(rc)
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
