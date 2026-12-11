// Command bus-post appends one line to a bus log:
//
//	bus-post [--at <YYYY-MM-DDTHH:MM>] <log> <TYPE> <project:role> <to> <text>
//
// It stamps the local clock itself. A time given with --at that is more than 2 min off the clock is refused: twice a
// line went out stamped in UTC or with a hand-typed time (10-20 23:45, 10-21 12:48). A time typed at the start of the
// text ("Crius 17:50", "Lead to P5 13:28") is held to the same 2 min (store.FormatLine; 31 such lines 10-23 to 10-25).
//
// A VERIFIED line must name a run log of Crius's own: a file under ~/.crius/runs whose header (first 20 lines) holds
// `sha: <sha>` and `pass: <N>` with N >= 1, for the sha the line checked: the one sha its ref names, else the first
// word after a ref like "row F-177" (`row F-177 · <sha> · …`). Twice a VERIFIED went out before its run (10-21 12:08 and
// 14:54). Other shas and numbers after the ref (a baseline, a CI run id) are free of it (Crius 10-29).
// The run log may be named by its path or by its bare name in ~/.crius/runs (crius:lead 11-10). A live walk (a criterion
// walked on the running app, no test run) has `walk: N` instead of `pass:`, and N `shot: <path>` lines, each an existing,
// non-empty screenshot.
//
// A text over the bus limit (300 runes) is posted cut, with the whole text in a note next to the bus log; a VERIFIED,
// NEED-OWNER or LEARNED is refused instead (overflow.go has the rules).
//
// A DONE from a lead listed in projects.toml leads whose GOAL block the goal report cannot read is posted, and one ALERT
// to the lead follows it with the parser's line, why and fix (goalcheck.go).
//
// A DONE from a project listed in $CRIUS_HOME/state/done-gate.projects (default ~/.crius) is refused unless its text
// names an evidence file (`evidence: <path>`) with item, sha, test, counts, exit 0, where and readback
// (donegate.go, docs/RULES.md §1).
//
// A NEED-OWNER is refused unless its text, or a .md question file it names, stands alone for an owner who did not
// follow the work: what it is about, what happened and where it came from, 1 to 3 options, a pick (ownerask.go,
// docs/RULES.md §4).
//
// A recipient name with a project part is lower case: a line to quotes:P5 went unread for 2 h (quotes:lead 04:58).
//
// A project's table in ~/.crius/bus.toml adds the guards in guards.go: hex words must be commits, and one live run at a
// time (the check and the write hold a lock on the bus log).
//
// An OWNER line from crius:lead to a project with an open card in the owner queue opens with the tag of one of its
// cards ("[queue q62] owner: …"), the only way it closes the card: answers relayed untagged left q62-q64 open for hours
// (Crius 11-01 17:19).
//
// A CORRECTED names its cause from docs/RULES.md §2.5 ("cause: stale context"); a second one of the same cause on its bus
// in 30 days also posts an ALERT on crius.log (cause.go).
//
// A DECISION from crius:lead on the AXI log that refers to Microsoft documentation names the page URL and "last updated
// <date>" (msdocs.go).
//
// An ORDER or ASK to someone with no live Claude Code session is posted and said, exit 5: crius:lead's ORDERs of 10-25
// 13:18 to crius:build went nowhere for hours. Posted, so a caller must not send it again.
//
// A line that asks a T3 Code thread role to act (DONE, NEED, ASK, FAIL, PASS, DECISION, CORRECTION, CORRECTED, ANSWER,
// ORDER, OWNER, READY, GO, PAUSE) is also handed to its thread with `t3 thread send` (threads.go): a bus line does not
// wake a thread. A role with no tab and no thread that is a window <project>:<role> of this machine's tmux server (the
// teams on the ThinkPad and the Legion) is typed into, as crius-tsend types (tmux.go).
//
// `bus-post --hold-lock <wait>` holds this machine's typing lock until stdin ends: crius-tsend on the Mac runs it over ssh
// so it and a bus-post here never type into one pane at once (tmux.go).
//
// Exit codes: 0 posted, 2 refused (nothing written), 3 refused: a hex word is no commit, 4 refused: a START while a live
// run is open, 5 posted, but a recipient has no live session (or the check failed), 6 refused: a time typed at the start
// of the text is off the clock, 7 refused: a READY with no pre-ready PASS record, 8 posted, but a thread or tmux window it
// names did not get it, or the tmux windows could not be listed (it wins over 5; stderr says both), 1 the write failed. 3, 4 and 6 are the codes the Quotes say.sh wrappers gave; 7 was agreed with
// quotes:lead.
package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/orzazade/crius/internal/ownerqueue"
	"github.com/orzazade/crius/internal/redact"
	"github.com/orzazade/crius/internal/runlog"
	"github.com/orzazade/crius/internal/store"
	"github.com/orzazade/crius/internal/wakewatch"
)

const maxSkew = 2 * time.Minute

var (
	shaRe  = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	pathRe = regexp.MustCompile(`(?:^|\s)((?:~|/)[^\s,;·]*)`)
	bareRe = regexp.MustCompile(`(?:^|\s)([A-Za-z0-9][A-Za-z0-9._-]*\.log)(?:$|[\s,;:.)])`) // a run log's bare name, no slash
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--hold-lock" {
		os.Exit(holdLock(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(run(os.Args[1:], time.Now(), os.Stderr))
}

// run posts the line, and logs a refusal to ~/.crius/logs/bus-post-refused.log: a refused line leaves no trace on the
// bus, and the daily scorecard counts repeats of a known mistake from this log (brief fixes-1025 item 7, E6).
func run(args []string, now time.Time, stderr io.Writer) int {
	var said bytes.Buffer
	rc := postLine(args, now, io.MultiWriter(stderr, &said))
	if rc != 2 && rc != rcNotCommit && rc != rcLiveOpen && rc != rcOffClock && rc != rcNoRecord {
		return rc
	}
	a := args
	if len(a) > 1 && a[0] == "--at" {
		a = a[2:]
	}
	who := "?"
	if len(a) >= 3 {
		who = a[2] + " " + a[1] + " " + filepath.Base(a[0])
	}
	reason, _, _ := strings.Cut(strings.TrimSpace(said.String()), "\n")
	line, _ := redact.Redact(fmt.Sprintf("%s rc=%d %s — %s", now.Format(time.RFC3339), rc, who, reason))
	if err := appendRefusal(line); err != nil {
		fmt.Fprintf(stderr, "bus-post: could not log the refusal: %v\n", err)
	}
	return rc
}

func appendRefusal(line string) error {
	dir := filepath.Join(store.Home(), "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "bus-post-refused.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(strings.ReplaceAll(line, "\n", " ") + "\n"); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func postLine(args []string, now time.Time, stderr io.Writer) int {
	stamp := now
	if len(args) > 0 && args[0] == "--at" {
		if len(args) < 2 {
			return refuse(stderr, "--at needs a time")
		}
		given, err := time.ParseInLocation("2006-01-02T15:04", args[1], now.Location())
		if err == nil { // in the repeated summer-time hour, the reading of the two that is near now (review of 1f3e18c)
			given, err = wakewatch.StampAt(args[1], now.Location(), now.Add(maxSkew))
		}
		if err != nil {
			return refuse(stderr, "--at %q is not YYYY-MM-DDTHH:MM local time", args[1])
		}
		if d := given.Sub(now); d > maxSkew || d < -maxSkew {
			return refuse(stderr, "--at %s is %s off the clock (%s local); leave --at out and bus-post stamps it",
				args[1], d.Round(time.Minute), now.Format("2006-01-02T15:04"))
		}
		stamp, args = given, args[2:]
	}
	if len(args) != 5 {
		return refuse(stderr, "usage: bus-post [--at YYYY-MM-DDTHH:MM] <log> <TYPE> <project:role> <to> <text>")
	}
	log, typ, from, to, text := args[0], args[1], args[2], args[3], args[4]
	if use, ok, err := store.RemoteCopy(log); err != nil {
		return refuse(stderr, "could not read the remote-copy marker: %v", err)
	} else if ok {
		return refuse(stderr, "%s is a copy of a bus on another machine, nothing posted: %s", log, use)
	}
	project, role, ok := strings.Cut(from, ":")
	if !ok {
		return refuse(stderr, "from %q is not project:role", from)
	}
	if n := upperName(to); n != "" {
		return refuse(stderr, "names after -> are lower case (quotes:p5), not %q", n)
	}
	if err := store.CheckTypedTime(project, role, text, stamp); err != nil {
		fmt.Fprintf(stderr, "bus-post: refused: %v\n", err)
		return rcOffClock
	}
	// A text over the limit is posted cut, with the whole text in a note (overflow.go); every check below reads the
	// whole text.
	posted, note, n := text, "", utf8.RuneCountInString(text)
	if n > store.MaxLen {
		if why, strict := strictTypes[typ]; strict {
			return refuse(stderr, "text is %d chars; the limit is %d. A %s is never cut (%s): shorten it",
				n, store.MaxLen, typ, why)
		}
		if strings.ContainsAny(text, "\n\r") {
			return refuse(stderr, "one line only")
		}
		if _, err := os.Stat(log); errors.Is(err, os.ErrNotExist) { // before the notes folder: a typo makes none
			return refuse(stderr, "no bus log at %s", log)
		}
		var err error
		if note, err = newNote(filepath.Join(filepath.Dir(log), "notes"), logProject(log), text, stamp); err != nil {
			fmt.Fprintln(stderr, "bus-post: write failed: the note for a text over the limit:", err)
			return 1
		}
		defer func() {
			if note != "" { // not posted: no note without its line
				os.Remove(note)
			}
		}()
		if posted, err = cutText(text, shown(note)); err != nil {
			return refuse(stderr, "text is %d chars; the limit is %d, and the note pointer %s leaves no room for a "+
				"cut line", n, store.MaxLen, shown(note))
		}
	}
	line, err := store.FormatLine(typ, project, role, posted, to, stamp)
	if err != nil {
		return refuse(stderr, "%v", err)
	}
	if typ == "VERIFIED" {
		if err := checkRunLog(text); err != nil {
			return refuse(stderr, "%v", err)
		}
	}
	if typ == "DONE" {
		if err := checkDoneEvidence(store.Home(), project, text, stderr); err != nil {
			return refuse(stderr, "%v", err)
		}
	}
	if typ == "NEED-OWNER" {
		if err := checkOwnerAsk(text); err != nil {
			return refuse(stderr, "%v", err)
		}
	}
	if typ == "CORRECTED" && causeOf(posted) == "" { // the posted text: a cut line must keep its cause (review P2-2)
		if causeOf(text) != "" {
			return refuse(stderr, "the cause is in the part of this long CORRECTED that is cut off the bus line; put cause: <name> near the start")
		}
		return refuse(stderr, "%s", noCause())
	}
	if typ == "OWNER" && from == "crius:lead" {
		if err := namesCard(store.Home(), now, to, logProject(log), text); err != nil {
			return refuse(stderr, "%v", err)
		}
	}
	if typ == "DECISION" && from == "crius:lead" && logProject(log) == "axi" {
		if err := namesMSDocs(text); err != nil {
			return refuse(stderr, "%v", err)
		}
	}
	all, err := loadGuards(store.Home())
	if err != nil {
		return refuse(stderr, "%v", err)
	}
	// The bus's own guards, and for the sha check also the sender's: a sha may be in the repos of either.
	bus := all[logProject(log)]
	repos, idDirs := bus.ShaRepos, bus.IDDirs
	if p := project; p != logProject(log) {
		repos, idDirs = append(slices.Clip(repos), all[p].ShaRepos...), append(slices.Clip(idDirs), all[p].IDDirs...)
	}
	if len(repos) > 0 {
		bad, err := checkShas(text, repos, idDirs)
		if err != nil {
			return refuse(stderr, "%v", err)
		}
		if len(bad) > 0 {
			fmt.Fprintf(stderr, "bus-post: refused: %s is not a commit in %s (an id that is no commit: SAY_NOT_SHA=%s)\n",
				strings.Join(bad, ", "), strings.Join(repos, ", "), strings.Join(bad, ","))
			return rcNotCommit
		}
	}
	if g := bus; typ == "READY" {
		if g.PrereadyDir == "" {
			g = all[project]
		}
		if g.PrereadyDir != "" {
			sha, ok, err := readyProven(text, g)
			if err != nil {
				return refuse(stderr, "%v", err)
			}
			switch {
			case sha == "":
				fmt.Fprintf(stderr, "bus-post: refused: a READY names the sha pre-ready passed, first: this one names no "+
					"commit (8-40 lower-case hex with a letter a-f: a short sha of digits only needs more characters)\n")
				return rcNoRecord
			case !ok:
				fmt.Fprintf(stderr, "bus-post: refused: %s, the first commit this READY names, has no pre-ready PASS record "+
					"in %s (run pre-ready on it first; name the sha it announces first)\n", sha, g.PrereadyDir)
				return rcNoRecord
			}
		}
	}
	// No O_CREATE: a typo in the path would start a bus nobody reads.
	f, err := store.OpenBus(log, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return refuse(stderr, "no bus log at %s", log)
	}
	if err == nil {
		// One writer at a time: the open-run check and the write hold this lock, so two STARTs at once cannot both
		// pass (Quotes 10-25 01:44, 02:20). It is released when f is closed.
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
	}
	if err == nil {
		// A last line without its newline would swallow this one.
		if last, ok := lastByte(f); ok && last != '\n' {
			f.Close()
			return refuse(stderr, "%s ends in the middle of a line", log)
		}
		if typ == "START" && bus.LiveWindowMin > 0 {
			st, serr := f.Stat()
			if serr != nil {
				f.Close()
				return refuse(stderr, "could not read %s for open runs: %v", log, serr)
			}
			open, rerr := openRuns(f, st.Size(), stamp, time.Duration(bus.LiveWindowMin)*time.Minute)
			if rerr != nil {
				f.Close()
				return refuse(stderr, "could not read %s for open runs: %v", log, rerr)
			}
			if len(open) > 0 {
				f.Close()
				fmt.Fprintf(stderr, "bus-post: refused: a live run is open (a START of the last %d min with no later DONE "+
					"or CORRECTION from its sender); wait for its DONE, or close your own with DONE or CORRECTION:\n%s\n",
					bus.LiveWindowMin, strings.Join(open, "\n"))
				return rcLiveOpen
			}
		}
		_, err = f.WriteString(line + "\n")
		if err == nil && note != "" {
			fmt.Fprintf(stderr, "bus-post: overflow: text is %d chars, the limit is %d; posted it cut, the whole text is "+
				"in %s\n", n, store.MaxLen, shown(note))
			note = "" // the line is written: keep its note
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "bus-post: write failed:", err)
		return 1
	}
	fileSender(filepath.Dir(filepath.Dir(log)), log, typ, from, now, stderr)
	if typ == "CORRECTED" {
		sayRepeat(filepath.Dir(filepath.Dir(log)), log, line, causeOf(posted), from, stamp, stderr)
	}
	// A thread role is woken by its thread, not by the bus (threads.go); a thread that got the line is read, and so is a
	// role whose live claude reads the bus through its own waiter.
	got, failed, out := deliver(filepath.Dir(filepath.Dir(log)), log, typ, from, to, line, stderr)
	rc := 0
	if failed {
		rc = rcNotDelivered
	}
	warnStopped(log, to, got, now, stderr) // said only: the line is posted, and the exit code stays as it is (stopped.go)
	// After delivery: the DONE is posted and delivered first, and the exit code stays as it is.
	if typ == "DONE" {
		goalAlert(store.Home(), log, from, stamp, stderr)
	}
	if typ == "ORDER" || typ == "ASK" {
		if dead, err := deadRecipients(to, logProject(log), got); err != nil {
			fmt.Fprintf(stderr, "bus-post: posted, but could not check who has a live session: %v\n", err)
			out.addAll("live session not checked (" + err.Error() + ")")
			rc = cmp.Or(rc, rcNoSession)
		} else if len(dead) > 0 {
			fmt.Fprintf(stderr, "bus-post: posted, but %s has no live session: nobody reads it until one starts "+
				"(start it, or send it to someone running)\n", strings.Join(dead, ", "))
			for _, d := range dead {
				out.add(d, "no live session")
			}
			rc = cmp.Or(rc, rcNoSession)
		}
	}
	if out != nil {
		out.print(stderr) // last, so a sender that keeps only the last line still sees every role
	}
	return rc
}

// deadRecipients gives each recipient of to with no live Claude Code session, leaving out the threads in got, which
// took the line. A bare name is a role on the bus's own project ("lead"), "crius" is crius:lead, and a whole team
// ("quotes:all") or "cc" is no one.
func deadRecipients(to, project string, got []string) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	ss, err := wakewatch.LiveSessions(home)
	if err != nil {
		return nil, err
	}
	live := map[string]bool{}
	for _, s := range ss {
		live[wakewatch.BusName(s.Name)] = true
	}
	var dead []string
	for _, n := range (&store.Line{To: to}).Recipients() { // the bus parser's names, "(cc …)" included
		n = strings.ToLower(n)
		switch {
		case n == "cc" || n == "all" || strings.HasSuffix(n, ":all"):
			continue
		case n == "crius":
			n = "crius:lead"
		case !strings.Contains(n, ":"):
			n = project + ":" + n
		}
		if !live[n] && !slices.Contains(dead, n) && !slices.Contains(got, n) {
			dead = append(dead, n)
		}
	}
	return dead, nil
}

// busRole gives a recipient name as project:role: a bare name is a role on the bus's own project, "crius" is
// crius:lead, and "" means a whole team or "cc" (no one).
func busRole(n, project string) string {
	n = strings.ToLower(n)
	switch {
	case n == "cc" || n == "all" || strings.HasSuffix(n, ":all"):
		return ""
	case n == "crius":
		return "crius:lead"
	case !strings.Contains(n, ":"):
		return project + ":" + n
	}
	return n
}

var openTag = regexp.MustCompile(`^\[queue (q\d+)\]`)

// namesCard refuses an owner answer Crius relays to a project with an open card in the owner queue unless the text
// opens with the tag of a card of that project, the only way such a line closes a card (Crius 11-01 17:19, a repeat:
// q62-q64 stayed open 5-6 h after their answers went to tamada:lead untagged). A card the owner answered in the pane is
// closed already and its tag still counts (review of V: crius-queue answer closes it, then hands Crius the tagged line).
// A tag of another project's card is refused: the sync would close that card. A card of Crius's own may go to anyone. A queue never set up has no cards; one
// that cannot be read is an error, not an empty queue.
func namesCard(home string, now time.Time, to, project, text string) error {
	q, err := ownerqueue.List(home, now)
	if errors.Is(err, ownerqueue.ErrNotSetUp) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("the owner queue cannot be read to check this answer's card: %v", err)
	}
	tagged := "" // the project of the card the opening tag names
	if m := openTag.FindStringSubmatch(text); m != nil {
		for _, r := range q.Rows {
			if r.ID == m[1] {
				tagged = strings.ToLower(r.From) // every row's From is its project ("Crius" for Crius's own)
			}
		}
	}
	var projects []string
	for _, n := range (&store.Line{To: to}).Recipients() {
		n = strings.ToLower(n)
		p, _, ok := strings.Cut(n, ":")
		switch {
		case n == "cc":
			continue
		case !ok && p == "crius":
		case !ok: // a bare role, or all: the bus's own project
			p = project
		}
		if !slices.Contains(projects, p) {
			projects = append(projects, p)
		}
	}
	if tagged == "crius" { // a card Crius added itself is answered to whoever acts on it (review r2 of V)
		return nil
	}
	if tagged != "" && !slices.Contains(projects, tagged) {
		return fmt.Errorf("the tag opening the text names a card of %s, but the line goes to %s", tagged, strings.Join(projects, ", "))
	}
	for _, p := range projects {
		var cards []string
		for _, r := range q.OpenRows() {
			if strings.ToLower(r.From) == p {
				cards = append(cards, r.ID+" ("+r.Title+")")
			}
		}
		if len(cards) == 0 || tagged == p {
			continue
		}
		have := "an open card: "
		if len(cards) > 1 {
			have = "open cards: "
		}
		split := ""
		if len(projects) > 1 {
			split = " Send one line per project."
		}
		return fmt.Errorf("%s has %s%s; open the text with [queue qN] of the card it answers: only a tag that opens an "+
			"OWNER line closes a card.%s", p, have, strings.Join(cards, ", "), split)
	}
	return nil
}

func refuse(stderr io.Writer, format string, args ...any) int {
	fmt.Fprintf(stderr, "bus-post: refused: "+format+"\n", args...)
	return 2
}

func lastByte(f *os.File) (byte, bool) {
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return 0, false
	}
	b := make([]byte, 1)
	if _, err := f.ReadAt(b, st.Size()-1); err != nil {
		return 0, false
	}
	return b[0], true
}

// checkedSha is the sha a VERIFIED line checked: the one sha its ref names (the text up to the first "·": `3622eda`,
// `main 3622eda (train-75)`), else the first word after the ref (`row F-177 · 3622eda · …`). A ref that names two is
// refused; a word of 7 or more digits counts as a sha there. A word runs between spaces, less the punctuation at its
// ends. Rules on the words around a sha elsewhere in
// the line ("baseline", "run") let a sha no run tested through, three reviews running (10-29).
func checkedSha(text string) (string, error) {
	ref, evidence, _ := strings.Cut(text, "·")
	var named []string
	for _, w := range strings.Fields(ref) {
		if w = strings.TrimFunc(w, unicode.IsPunct); shaRe.MatchString(w) && !slices.Contains(named, w) {
			named = append(named, w)
		}
	}
	switch {
	case len(named) == 1:
		return named[0], nil
	case len(named) > 1:
		return "", fmt.Errorf("the ref of a VERIFIED line names %s: name the one sha it checked, then \"·\"", strings.Join(named, " and "))
	}
	if f := strings.Fields(evidence); len(f) > 0 {
		if w := strings.TrimFunc(f[0], unicode.IsPunct); shaRe.MatchString(w) {
			return w, nil
		}
	}
	return "", errors.New("a VERIFIED line names the sha it checked: in its ref, or first after a ref with none (row F-177 · <sha> · …)")
}

// checkRunLog passes when the sha the text checked (checkedSha) is the sha in the header of a run log the text names,
// under ~/.crius/runs, with a pass count of at least 1. Naming a sha no run tested is the mistake it stops; other shas
// and numbers after the ref (a baseline, a CI run id) are free of this check (a project's guards may still check them).
func checkRunLog(text string) error {
	sha, err := checkedSha(text)
	if err != nil {
		return err
	}
	runs, err := filepath.Abs(filepath.Join(store.Home(), "runs"))
	if err == nil {
		runs, err = filepath.EvalSymlinks(runs)
	}
	if err != nil {
		return fmt.Errorf("no runs folder for run logs: %v", err)
	}
	var problems, ran []string
	// prove takes a named run log (p as named, real its path with links resolved): it must be in runs and pass
	prove := func(p, real string) {
		if !strings.HasPrefix(real, runs+string(filepath.Separator)) {
			problems = append(problems, p+" is not under "+runs)
			return
		}
		sha, err := runlog.Proven(p, real)
		if err != nil {
			problems = append(problems, err.Error())
			return
		}
		ran = append(ran, sha)
	}
	for _, m := range pathRe.FindAllStringSubmatch(text, -1) {
		p := m[1]
		if strings.HasPrefix(p, "~/") {
			home, _ := os.UserHomeDir()
			p = filepath.Join(home, p[2:])
		}
		real, err := filepath.EvalSymlinks(p)
		if t := strings.TrimRightFunc(p, unicode.IsPunct); err != nil && t != p { // "log <path>. Next" (Crius 10-24)
			if t == "" { // "/...": no path
				continue
			}
			p = t
			real, err = filepath.EvalSymlinks(p)
		}
		if errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, p+" does not exist")
			continue
		} else if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		prove(p, real)
	}
	// a run log named bare ("run log crius-cd8c7c0.log"), as crius:lead wrote it 11-10 16:39: looked up in runs
	for _, m := range bareRe.FindAllStringSubmatch(text, -1) {
		real, err := filepath.EvalSymlinks(filepath.Join(runs, m[1]))
		if err != nil {
			problems = append(problems, m[1]+" is not in "+runs)
			continue
		}
		prove(m[1], real)
	}
	// Other paths (an evidence folder, say) may stand beside the run log; only an unproven sha refuses the line. The
	// line may shorten the run's sha, never lengthen it.
	if slices.ContainsFunc(ran, func(r string) bool { return strings.HasPrefix(r, sha) }) {
		return nil
	}
	if len(ran) == 0 {
		return errors.New(strings.Join(append([]string{"a VERIFIED line names its run log (a file under ~/.crius/runs, by path or bare name, " +
			"with `sha:` and `pass:` in its header; a live walk has `walk: N` and N `shot: <path>` lines instead of `pass:`)"}, problems...), "; "))
	}
	problems = append(problems, fmt.Sprintf("no passing run log named here ran %s (they ran: %s)",
		sha, strings.Join(ran, ", ")))
	return errors.New(strings.Join(problems, "; "))
}
