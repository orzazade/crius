// Command crius-qa-watch tells a team's lead when QA writes a comment on a work item handed to QA (12-11: QA posted rows
// 53-58 on 97775 at 18:19 and nobody saw them for 4 hours).
//
//	crius-qa-watch            one run (the launchd job, every 10 min)
//	crius-qa-watch -dry-run   read Azure DevOps and print what a run would post; posts nothing, writes no state
//
// The config is <home>/state/qa-watch.tsv, one work item per line; # starts a comment, blank lines are skipped:
//
//	<team> <work-item-id>                                  post to <home>/bus/<team>.log with <home>/bin/bus-post
//	<team> <work-item-id> <bus-post command> <log there>   a team whose live bus is on another machine
//	quotes 97775 ~/.crius/bin/bus-post-legion /home/crius/.crius/bus/quotes.log
//
// Each run reads every listed work item's comments with the signed-in az CLI (organisation Appxite; reads only). A comment
// not seen before and not written by the signed-in az user (our agents post as the owner's account) is posted as one
// NEED from crius:qa-watch to <team>:lead. The comment ids seen are kept in <home>/state/qa-watch-seen.tsv; a work item
// seen for the first time has its comments recorded without a post. A comment whose line the bus did not take stays
// unseen and is tried again next run.
//
// A run that cannot look (no config, a bad line, an az error) or cannot post fails, and each cause goes to Crius's bus as
// one ALERT a day (numbers blanked, so one cause is said once; <home>/state/qa-watch-alerts.tsv). A work item that could
// not be read keeps its seen ids as they were.
//
// Exit codes: 0 looked at every work item and posted every new comment, 1 a cause above (stderr says which), 2 bad
// arguments.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/orzazade/crius/internal/store"
)

// azRunner runs the az CLI and gives its stdout. Tests replace it; no test reaches the network.
type azRunner func(ctx context.Context, args ...string) ([]byte, error)

func main() {
	err := run(store.Home(), time.Now(), os.Args[1:], realAz, os.Stdout)
	var u usage
	switch {
	case errors.As(err, &u):
		fmt.Fprintln(os.Stderr, "crius-qa-watch:", err)
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, "crius-qa-watch:", err)
		os.Exit(1)
	}
}

type usage string

func (u usage) Error() string { return string(u) }

const (
	org     = "https://dev.azure.com/Appxite"
	from    = "crius:qa-watch"
	snippet = 120 // runes of the comment in the bus line
)

var (
	teamRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	wiRe   = regexp.MustCompile(`^[1-9][0-9]*$`)
)

// item is one config line.
type item struct {
	team, wi string
	cmd, log string // the bus-post command and the log it is given
}

func (it item) key() string { return it.team + "\t" + it.wi }

func run(home string, now time.Time, args []string, az azRunner, out io.Writer) error {
	dry := false
	switch {
	case len(args) == 1 && args[0] == "-dry-run":
		dry = true
	case len(args) != 0:
		return usage("usage: crius-qa-watch [-dry-run]")
	}
	w := &watch{home: home, now: now, az: az, out: out, dry: dry}
	w.look()
	return w.finish()
}

type watch struct {
	home   string
	now    time.Time
	az     azRunner
	out    io.Writer
	dry    bool
	causes []string // why this run could not look or post, one line each
}

func (w *watch) state(name string) string { return filepath.Join(w.home, "state", name) }

func (w *watch) fail(format string, a ...any) {
	w.causes = append(w.causes, strings.Join(strings.Fields(fmt.Sprintf(format, a...)), " "))
}

// look reads the config and every work item's comments, posts the new ones and writes what it saw.
func (w *watch) look() {
	items, err := w.config()
	if err != nil {
		w.fail("%v", err)
		return
	}
	if !w.dry {
		unlock, err := w.lock()
		if err != nil {
			w.fail("%v", err)
			return
		}
		defer unlock()
	}
	seen, err := readSeen(w.state("qa-watch-seen.tsv"))
	if err != nil {
		w.fail("reading the seen comments: %v", err)
		return
	}
	me, err := w.azOut("account", "show", "--query", "user.name", "-o", "tsv")
	if err == nil && me == "" {
		err = errors.New("no signed-in user")
	}
	if err != nil {
		w.fail("az account show: %v", err)
		return
	}
	changed := false
	for _, it := range items {
		if w.item(it, me, seen) {
			changed = true
		}
	}
	if changed && !w.dry {
		if err := writeSeen(w.state("qa-watch-seen.tsv"), seen); err != nil {
			w.fail("writing the seen comments: %v", err)
		}
	}
}

// item looks at one work item and says whether its seen ids changed.
func (w *watch) item(it item, me string, seen map[string]map[int64]bool) bool {
	cs, err := w.comments(it.wi)
	if err != nil {
		w.fail("work item %s (%s): %v", it.wi, it.team, err)
		return false
	}
	ids, known := seen[it.key()]
	if !known {
		ids = map[int64]bool{}
		for _, c := range cs {
			ids[c.ID] = true
		}
		seen[it.key()] = ids
		fmt.Fprintf(w.out, "%s %s: first sight, %d comments recorded as seen, none posted\n", it.team, it.wi, len(cs))
		w.list(it, cs, me, nil)
		return true
	}
	changed, posted := false, 0
	for _, c := range cs {
		if ids[c.ID] {
			continue
		}
		if strings.EqualFold(c.CreatedBy.UniqueName, me) {
			ids[c.ID], changed = true, true
			continue
		}
		text := fmt.Sprintf("new QA comment %s#%d by %s: %s", it.wi, c.ID, c.CreatedBy.DisplayName,
			shortHex(cut(plain(c.Text), snippet)))
		if w.dry {
			fmt.Fprintf(w.out, "would post NEED %s:lead: %s\n", it.team, text)
			continue
		}
		if err := post(it.cmd, it.log, "NEED", it.team+":lead", text); err != nil {
			w.fail("work item %s comment %d: %v", it.wi, c.ID, err)
			continue
		}
		ids[c.ID], changed = true, true
		posted++
	}
	fmt.Fprintf(w.out, "%s %s: %d comments, %d posted\n", it.team, it.wi, len(cs), posted)
	w.list(it, cs, me, ids)
	return changed
}

// list prints each comment in a dry run: id, time, author, whether it is ours, seen or new, and its first 60 runes.
func (w *watch) list(it item, cs []comment, me string, ids map[int64]bool) {
	if !w.dry {
		return
	}
	for _, c := range cs {
		state := "new"
		switch {
		case ids == nil:
			state = "first sight"
		case ids[c.ID]:
			state = "seen"
		case strings.EqualFold(c.CreatedBy.UniqueName, me):
			state = "ours"
		}
		fmt.Fprintf(w.out, "  %s#%d %s %s [%s]: %s\n", it.wi, c.ID, c.CreatedDate, c.CreatedBy.DisplayName, state, cut(plain(c.Text), 60))
	}
}

type comment struct {
	ID          int64  `json:"id"`
	Text        string `json:"text"`
	IsDeleted   bool   `json:"isDeleted"`
	CreatedDate string `json:"createdDate"`
	CreatedBy   struct {
		DisplayName string `json:"displayName"`
		UniqueName  string `json:"uniqueName"`
	} `json:"createdBy"`
}

// comments reads every comment of a work item, oldest id first. A page cut short (fewer comments than totalCount) is an
// error: a comment not read is not "no new comment".
func (w *watch) comments(wi string) ([]comment, error) {
	project, err := w.azOut("boards", "work-item", "show", "--org", org, "--id", wi,
		"--query", `fields."System.TeamProject"`, "-o", "tsv")
	if err == nil && project == "" {
		err = errors.New("no project")
	}
	if err != nil {
		return nil, fmt.Errorf("az boards work-item show: %w", err)
	}
	var all []comment
	total, token := 0, ""
	for page := 0; ; page++ {
		if page == 50 {
			return nil, errors.New("comments: more than 50 pages")
		}
		q := []string{"$top=200", "includeDeleted=true"} // deleted ones too, so the count holds whatever totalCount counts
		if token != "" {
			q = append(q, "continuationToken="+token)
		}
		args := append([]string{"devops", "invoke", "--org", org, "--area", "wit", "--resource", "comments",
			"--route-parameters", "project=" + project, "workItemId=" + wi, "--api-version", "7.1-preview",
			"--http-method", "GET", "--query-parameters"}, q...)
		b, err := w.runAz(append(args, "-o", "json")...)
		if err != nil {
			return nil, fmt.Errorf("az devops invoke comments: %w", err)
		}
		var p struct {
			TotalCount        int       `json:"totalCount"`
			ContinuationToken string    `json:"continuationToken"`
			Comments          []comment `json:"comments"`
		}
		if err := json.Unmarshal(b, &p); err != nil {
			return nil, fmt.Errorf("az devops invoke comments: %v", err)
		}
		all, total, token = append(all, p.Comments...), p.TotalCount, p.ContinuationToken
		if token == "" {
			break
		}
	}
	if len(all) < total {
		return nil, fmt.Errorf("read %d comments of %d", len(all), total)
	}
	all = slices.DeleteFunc(all, func(c comment) bool { return c.IsDeleted })
	slices.SortFunc(all, func(a, b comment) int { return cmp.Compare(a.ID, b.ID) })
	return all, nil
}

func (w *watch) runAz(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return w.az(ctx, args...)
}

func (w *watch) azOut(args ...string) (string, error) {
	b, err := w.runAz(args...)
	return strings.TrimSpace(string(b)), err
}

// azBin is the az the job runs. Tests replace it.
var azBin = "az"

// realAz runs az; its error carries az's stderr on one line. At the time limit its whole process group goes: Homebrew's
// az is a bash script that starts python without exec, so killing bash alone leaves python holding the pipe and the run
// (and its lock) hangs with no ALERT.
func realAz(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, azBin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%v: %s", err, strings.Join(strings.Fields(stderr.String()), " "))
	}
	return out, nil
}

var tag = regexp.MustCompile(`<[^>]*>`)

// plain is a comment's HTML as text: tags gone, entities decoded, white space collapsed.
func plain(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tag.ReplaceAllString(s, " "))), " ")
}

var (
	busWord   = regexp.MustCompile(`[0-9A-Za-z_-]+`)
	guardWord = regexp.MustCompile(`^[0-9a-f]{8,40}$`)
)

// shortHex cuts each word of QA's text that bus-post's hex guard would test as a commit (8-40 lower-case hex with a
// letter: an image tag, a short id) to its first 7 and "…". On a team bus with the guard such a word is no commit and the
// line is refused; SAY_NOT_SHA cannot help there, as it does not travel through an ssh wrapper (bus-post-legion).
func shortHex(s string) string {
	return busWord.ReplaceAllStringFunc(s, func(w string) string {
		if guardWord.MatchString(w) && strings.ContainsAny(w, "abcdef") {
			return w[:7] + "…"
		}
		return w
	})
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// config reads qa-watch.tsv. Any line it cannot use fails the whole run: a list read in part is a watch that is off.
func (w *watch) config() ([]item, error) {
	file := w.state("qa-watch.tsv")
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("reading the config: %v", err)
	}
	var items []item
	for n, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		bad := func(why string) error { return fmt.Errorf("%s line %d: %s", file, n+1, why) }
		if len(f) != 2 && len(f) != 4 {
			return nil, bad("want <team> <work-item-id> [<bus-post command> <log>]")
		}
		if !teamRe.MatchString(f[0]) || !wiRe.MatchString(f[1]) {
			return nil, bad(fmt.Sprintf("%q is not a team and a work item id", f[0]+" "+f[1]))
		}
		it := item{team: f[0], wi: f[1], cmd: filepath.Join(w.home, "bin", "bus-post"), log: filepath.Join(w.home, "bus", f[0]+".log")}
		if len(f) == 4 {
			it.cmd, it.log = f[2], f[3]
			if c, ok := strings.CutPrefix(it.cmd, "~/"); ok {
				h, err := os.UserHomeDir()
				if err != nil {
					return nil, err
				}
				it.cmd = filepath.Join(h, c)
			}
		}
		if slices.ContainsFunc(items, func(o item) bool { return o.key() == it.key() }) {
			return nil, bad("listed twice")
		}
		items = append(items, it)
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("%s lists no work item", file)
	}
	return items, nil
}

// readSeen gives the seen comment ids of each team and work item. A work item with a row is no longer at first sight,
// even with no ids.
func readSeen(file string) (map[string]map[int64]bool, error) {
	seen := map[string]map[int64]bool{}
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return seen, nil
	}
	if err != nil {
		return nil, err
	}
	for n, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			return nil, fmt.Errorf("%s line %d: want team, work item, ids", file, n+1)
		}
		ids := map[int64]bool{}
		for _, s := range strings.Fields(f[2]) {
			id, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%s line %d: %v", file, n+1, err)
			}
			ids[id] = true
		}
		seen[f[0]+"\t"+f[1]] = ids
	}
	return seen, nil
}

// writeSeen writes the whole list to a new file and renames it over the old one: a run stopped half way leaves the old
// list, never half a list.
func writeSeen(file string, seen map[string]map[int64]bool) error {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(seen)) {
		var ids []string
		for _, id := range slices.Sorted(maps.Keys(seen[k])) {
			ids = append(ids, strconv.FormatInt(id, 10))
		}
		b.WriteString(k + "\t" + strings.Join(ids, " ") + "\n")
	}
	if err := os.WriteFile(file+".new", []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// lock holds the watch's lock: a run by hand and the launchd run never post one comment twice.
func (w *watch) lock() (func(), error) {
	file := w.state("qa-watch.lock")
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("locking %s: %w", file, err)
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

// varies is what changes from run to run in one cause: a GUID (az's trace ids) or a number.
var varies = regexp.MustCompile(`[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}|[0-9]+`)

// finish says each cause: on stderr always, and to Crius's bus as an ALERT once a day per cause. A dry run only prints.
func (w *watch) finish() error {
	if len(w.causes) == 0 {
		return nil
	}
	if w.dry {
		for _, c := range w.causes {
			fmt.Fprintln(w.out, "would ALERT crius:lead: crius-qa-watch "+c)
		}
		return errors.New(strings.Join(w.causes, "; "))
	}
	day := w.now.Format("2006-01-02")
	file := w.state("qa-watch-alerts.tsv")
	old, _ := os.ReadFile(file)
	var said []string
	for _, l := range strings.Split(string(old), "\n") {
		if strings.HasPrefix(l, day+"\t") {
			said = append(said, l)
		}
	}
	errs := []error{errors.New(strings.Join(w.causes, "; "))}
	for _, c := range w.causes {
		row := day + "\t" + varies.ReplaceAllString(c, "N")
		if slices.Contains(said, row) {
			continue
		}
		if err := post(filepath.Join(w.home, "bin", "bus-post"), filepath.Join(w.home, "bus", "crius.log"), "ALERT", "crius:lead",
			"crius-qa-watch "+c); err != nil {
			errs = append(errs, err)
			continue // not said: say it next run
		}
		said = append(said, row)
	}
	if err := os.WriteFile(file, []byte(strings.Join(said, "\n")+"\n"), 0o644); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

var hexWord = regexp.MustCompile(`^[0-9A-Fa-f]{7,40}$`)

// post sends one bus line with bus-post's arguments. Exit 5 and 8 are posted (a recipient or thread not reached). A hex
// word in the text is a comment id or QA's words, never a commit: bus-post is told so (SAY_NOT_SHA). A command that
// hangs (ssh to a machine that sleeps) is stopped with its process group after two minutes.
func post(cmdPath, log, typ, to, text string) error {
	var notSha []string
	for _, w := range strings.FieldsFunc(text, func(r rune) bool {
		return !(r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) {
		if hexWord.MatchString(w) {
			notSha = append(notSha, w)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, cmdPath, log, typ, from, to, text)
	cmd.Env = append(os.Environ(), "SAY_NOT_SHA="+strings.Join(notSha, ","))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	got, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if errors.As(err, &ee) && (ee.ExitCode() == 5 || ee.ExitCode() == 8) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s to %s: %v: %s", filepath.Base(cmdPath), filepath.Base(log), err, strings.Join(strings.Fields(string(got)), " "))
	}
	return nil
}
