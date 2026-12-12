package wakewatch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/goal"
	"github.com/orzazade/crius/internal/testutil"
)

// The two real stalls these tests copy, with the teams renamed: a bet lead posted a DONE, its claude exited (no
// session, nothing in a tab) and it stayed silent 4 h (12-10 13:54..18:02); another bet lead posted an INFO and stayed
// silent nearly 3 days while other roles posted to it (12-06 22:14..12-09 19:33). Wakewatch said nothing: every check
// it had looked at a live session, a tab or a line to Crius.

const openMilestones = "- [x] W1 · 1a2b3c4\n- [x] W2 · 5d6e7f8\n- [~] W3 fresh edges\n- [ ] W4 paper run\n- [ ] W5 live\n"
const doneMilestones = "- [x] W1 · 1a2b3c4\n- [x] W2 · 5d6e7f8\n"

// betHome is a home with one project: its bus, its lead's GOAL block with these milestones, its repo /repos/<project>
// in projects.toml, and the bet list.
func betHome(t *testing.T, project, bus, milestones, bets string) string {
	t.Helper()
	home := setup(t, map[string]string{project + ".log": bus})
	status := filepath.Join(home, project+"-STATUS.md")
	testutil.Write(t, filepath.Join(home, "projects.toml"), fmt.Sprintf("[projects.%s]\nleads = { lead = %q }\nrepos = [%q]\n",
		project, status, "/repos/"+project))
	text := "# " + project + "\n\n## GOAL (2026-12-06 02:24)\nGoal: find an edge.\n" + milestones +
		"Done: 40% (2 of 5 milestones)\nNext: wave 3\nNeeds owner: nothing\n"
	if _, err := goal.ParseGoal(text); err != nil { // the fixture itself must be a readable GOAL block
		t.Fatal(err)
	}
	testutil.Write(t, status, text)
	testutil.Write(t, BetsFile(home), bets)
	return home
}

// stallLines gives the lines sent that say who stalled.
func stallLines(sent []string, who string) []string {
	var out []string
	for _, s := range sent {
		if strings.Contains(s, who+" stalled") {
			out = append(out, s)
		}
	}
	return out
}

func runBets(t *testing.T, home string, f *fake, at time.Time) {
	t.Helper()
	if err := Run(f.deps(home, at)); err != nil {
		t.Fatal(at, err)
	}
}

// 12-10: a DONE, then the lead's claude exited; Crius's next line came 4 h later, after the owner noticed.
const huntBus = "2026-12-10T12:31 DECISION crius:lead -> acme-hunt:lead — Context 396K: write your 1-page handoff into STATUS.md now\n" +
	"2026-12-10T12:32 DONE acme-hunt:lead -> crius:lead — handoff ready (db06adb): STATUS.md 'Handoff' has the GOAL state\n" +
	"2026-12-10T12:35 ACK acme-hunt:lead -> crius:lead — restarted on max1: bus waiter armed, 4 pods healthy\n" +
	"2026-12-10T12:57 ALERT crius:ingest -> acme-hunt:lead — context 172K: write your 1-page handoff\n" +
	"2026-12-10T13:48 DONE acme-hunt:lead -> crius:lead — wave 2 B (new small-account edges) done, none passes\n" +
	"2026-12-10T13:48 DECISION crius:lead -> acme-hunt:lead — Owner said: \"don't wait, find +70%/yr\". Do not idle on the paper run\n" +
	"2026-12-10T13:49 ACK acme-hunt:lead -> crius:lead — wave 3 started: research agent writes ranked fresh ideas into RESEARCH.md\n" +
	"2026-12-10T13:54 DONE acme-hunt:lead -> crius:lead — wave 3 W3-1 (short new perps from day 2) FAIL: n=345, mean +0.6%, t 0.25\n"

func huntCommits() map[string][]time.Time {
	return map[string][]time.Time{"/repos/acme-hunt": {
		time.Date(2026, 12, 10, 13, 53, 28, 0, time.Local),
		time.Date(2026, 12, 10, 13, 54, 29, 0, time.Local),
		time.Date(2026, 12, 10, 13, 54, 41, 0, time.Local)}}
}

func TestABetLeadWhoseClaudeExitedAfterADoneIsFlaggedOnceAfter2h(t *testing.T) {
	home := betHome(t, "acme-hunt", huntBus, openMilestones, "acme-hunt  # money bet\n")
	f := &fake{commits: huntCommits()} // no session and no tab: its claude has exited
	day := func(h, m int) time.Time { return time.Date(2026, 12, 10, h, m, 0, 0, time.Local) }
	runBets(t, home, f, day(15, 54)) // the last commit was 13:54:41: not 2 h yet
	if got := stallLines(f.sent, "acme-hunt:lead"); len(got) != 0 {
		t.Fatalf("flagged before 2 h of silence: %q", got)
	}
	runBets(t, home, f, day(15, 55))
	got := stallLines(f.sent, "acme-hunt:lead")
	if len(got) != 1 {
		t.Fatalf("want one stall line for acme-hunt:lead at 15:55, got %d; sent: %q", len(got), f.sent)
	}
	if !strings.HasPrefix(got[0], Prefix) || !strings.Contains(got[0], "W3-1 (short new perps from day 2) FAIL") {
		t.Fatalf("the stall line must be a WAKEWATCH line quoting the role's last line: %q", got[0])
	}
	runBets(t, home, f, day(16, 30))
	runBets(t, home, f, day(17, 59))
	if got := stallLines(f.sent, "acme-hunt:lead"); len(got) != 1 {
		t.Fatalf("one alarm per stall, got %d: %q", len(got), got)
	}
	// the lead comes back (18:02 line and commit), then stalls again: a new alarm 2 h later
	testutil.Write(t, filepath.Join(home, "bus", "acme-hunt.log"), huntBus+
		"2026-12-10T18:02 ACK acme-hunt:lead -> crius:lead — lead restarted; W3-2 oi_spike pass rule committed before data\n")
	f.commits["/repos/acme-hunt"] = append(f.commits["/repos/acme-hunt"], time.Date(2026, 12, 10, 18, 2, 52, 0, time.Local))
	runBets(t, home, f, day(18, 10))
	runBets(t, home, f, day(20, 2))
	if got := stallLines(f.sent, "acme-hunt:lead"); len(got) != 1 {
		t.Fatalf("flagged again before 2 h of new silence: %q", got)
	}
	runBets(t, home, f, day(20, 5))
	got = stallLines(f.sent, "acme-hunt:lead")
	if len(got) != 2 || !strings.Contains(got[1], "W3-2 oi_spike") {
		t.Fatalf("want a second alarm naming the 18:02 line after the second stall, got %q", got)
	}
}

// 12-06 22:14 .. 12-09 19:33: the lead's INFO, then only other roles' lines to it.
const buyBus = "2026-12-06T21:52 NEED widget-buy:lead -> crius:lead — Please complete deploy PR 41\n" +
	"2026-12-06T21:58 DECISION crius:lead -> widget-buy:lead — Deploy PR 41 completed. Run the baseline calls\n" +
	"2026-12-06T22:14 INFO widget-buy:lead -> crius:lead — phase 2 done: develop vs new answers 50/50 equal; median 49.9 vs 0.4 ms\n" +
	"2026-12-07T06:07 INFO tools:build -> widget-buy:lead — tools phase 1 installing now\n" +
	"2026-12-07T06:09 INFO tools:build -> widget-buy:lead — my 06:07 INFO went to a typo\n" +
	"2026-12-07T09:47 INFO tools:build -> widget-buy:lead — Heads-up: the guard goes on now\n"

// One alarm per stall hid synapse:lead for 32 h (12-11 04:15 .. 12-12 12:17): the one alarm was typed into Crius's tab at
// 06:18 and scrolled away. A stall that lasts is said again every 6 h (remindAfter).
func TestABetLeadSilentForDaysWhileOthersPostToItIsRemindedEvery6h(t *testing.T) {
	home := betHome(t, "widget-buy", buyBus, openMilestones, "# bets\nwidget-buy\n")
	f := &fake{commits: map[string][]time.Time{"/repos/widget-buy": {time.Date(2026, 12, 6, 22, 14, 7, 0, time.Local)}}}
	runBets(t, home, f, time.Date(2026, 12, 7, 0, 15, 0, 0, time.Local))
	got := stallLines(f.sent, "widget-buy:lead")
	if len(got) != 1 || !strings.Contains(got[0], "phase 2 done") {
		t.Fatalf("want one stall line for widget-buy:lead quoting its 22:14 INFO, got %q; sent: %q", got, f.sent)
	}
	// lines from other roles to it are not its own: 06:10 is under 6 h after the 00:15 alarm (still 1), 09:50 is past it
	// (2), and each later look past 6 h from the last alarm says it again (3, 4)
	for _, at := range []time.Time{time.Date(2026, 12, 7, 6, 10, 0, 0, time.Local), time.Date(2026, 12, 7, 9, 50, 0, 0, time.Local),
		time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local), time.Date(2026, 12, 9, 19, 0, 0, 0, time.Local)} {
		runBets(t, home, f, at)
	}
	if got := stallLines(f.sent, "widget-buy:lead"); len(got) != 4 {
		t.Fatalf("an alarm, then one more each 6 h the stall lasts: want 4, got %d: %q", len(got), got)
	}
}

func TestANonBetProjectStaysQuiet(t *testing.T) {
	home := betHome(t, "acme-hunt", huntBus, openMilestones, "# no bet today\n")
	f := &fake{commits: huntCommits()}
	runBets(t, home, f, time.Date(2026, 12, 10, 17, 0, 0, 0, time.Local))
	if got := stallLines(f.sent, "acme-hunt:lead"); len(got) != 0 {
		t.Fatalf("a project not on the bet list was flagged: %q", got)
	}
}

func TestABetWhoseGoalIsAllDoneStaysQuiet(t *testing.T) {
	home := betHome(t, "acme-hunt", huntBus, doneMilestones, "acme-hunt\n")
	f := &fake{commits: huntCommits()}
	runBets(t, home, f, time.Date(2026, 12, 10, 17, 0, 0, 0, time.Local))
	if got := stallLines(f.sent, "acme-hunt:lead"); len(got) != 0 {
		t.Fatalf("a bet with no open milestone was flagged: %q", got)
	}
}

func TestACommitWithin2hKeepsABetQuiet(t *testing.T) {
	home := betHome(t, "acme-hunt", huntBus, openMilestones, "acme-hunt\n")
	c := huntCommits()
	c["/repos/acme-hunt"] = append(c["/repos/acme-hunt"], time.Date(2026, 12, 10, 15, 0, 0, 0, time.Local))
	f := &fake{commits: c}
	runBets(t, home, f, time.Date(2026, 12, 10, 16, 30, 0, 0, time.Local))
	if got := stallLines(f.sent, "acme-hunt:lead"); len(got) != 0 {
		t.Fatalf("a bet with a commit 90 min ago was flagged: %q", got)
	}
	runBets(t, home, f, time.Date(2026, 12, 10, 17, 1, 0, 0, time.Local))
	if got := stallLines(f.sent, "acme-hunt:lead"); len(got) != 1 {
		t.Fatalf("2 h after that commit it is a stall: %q", f.sent)
	}
}

// A list, bus, GOAL or repo that cannot be read is said, never skipped.
func TestABetThatCannotBeReadIsSaid(t *testing.T) {
	at := time.Date(2026, 12, 10, 17, 0, 0, 0, time.Local)
	cases := []struct {
		name, want string
		change     func(home string, f *fake)
	}{
		{"no list", "bets.projects", func(home string, f *fake) { os.Remove(BetsFile(home)) }},
		{"no bus", "acme-hunt.log", func(home string, f *fake) { os.Remove(filepath.Join(home, "bus", "acme-hunt.log")) }},
		{"repo unread", "not a git repository", func(home string, f *fake) {
			f.commitErr = map[string]error{"/repos/acme-hunt": fmt.Errorf("not a git repository")}
		}},
		{"not in projects.toml", "not in projects.toml", func(home string, f *fake) {
			testutil.Write(t, BetsFile(home), "acme-hunt\nghost-bet\n")
		}},
		{"goal unread", "acme-hunt-STATUS.md", func(home string, f *fake) { os.Remove(filepath.Join(home, "acme-hunt-STATUS.md")) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := betHome(t, "acme-hunt", huntBus, openMilestones, "acme-hunt\n")
			// a fresh commit: only the failed read may speak
			f := &fake{commits: map[string][]time.Time{"/repos/acme-hunt": {at.Add(-time.Minute)}}}
			c.change(home, f)
			runBets(t, home, f, at)
			runBets(t, home, f, at.Add(5*time.Minute)) // a failed look is said on its second run in a row (looks.go)
			n := 0
			for _, s := range f.sent {
				if strings.Contains(s, c.want) && strings.Contains(s, "stall") {
					n++
				}
			}
			if n != 1 {
				t.Fatalf("want one line saying the bet stall check could not read %q, got: %q", c.want, f.sent)
			}
		})
	}
}

// A bet that stays unreadable for hours is said once, not every 20 min; once it reads again and then breaks again, it is
// said again.
func TestABetThatStaysUnreadableIsSaidOnceUntilItReadsAgain(t *testing.T) {
	home := betHome(t, "acme-hunt", huntBus, openMilestones, "acme-hunt\n")
	at := time.Date(2026, 12, 10, 14, 0, 0, 0, time.Local)
	f := &fake{commits: map[string][]time.Time{"/repos/acme-hunt": {at.Add(-time.Minute)}}}
	goal := filepath.Join(home, "acme-hunt-STATUS.md")
	good, err := os.ReadFile(goal)
	if err != nil {
		t.Fatal(err)
	}
	unreadLines := func() int {
		n := 0
		for _, s := range f.sent {
			if strings.Contains(s, "cannot read the GOAL") {
				n++
			}
		}
		return n
	}
	os.Remove(goal)
	for i := 0; i <= 24; i++ { // every 5 min for 2 h
		f.commits["/repos/acme-hunt"] = []time.Time{at.Add(time.Duration(5*i-1) * time.Minute)}
		runBets(t, home, f, at.Add(time.Duration(5*i)*time.Minute))
	}
	if n := unreadLines(); n != 1 {
		t.Fatalf("an unreadable GOAL for 2 h is said once, got %d: %q", n, f.sent)
	}
	testutil.Write(t, goal, string(good))
	at = at.Add(125 * time.Minute)
	f.commits["/repos/acme-hunt"] = []time.Time{at.Add(-time.Minute)}
	runBets(t, home, f, at)
	runBets(t, home, f, at.Add(5*time.Minute))
	os.Remove(goal)
	for i := 2; i <= 3; i++ {
		f.commits["/repos/acme-hunt"] = []time.Time{at.Add(time.Duration(5*i-1) * time.Minute)}
		runBets(t, home, f, at.Add(time.Duration(5*i)*time.Minute))
	}
	if n := unreadLines(); n != 2 {
		t.Fatalf("broken again after it read fine: said again, got %d: %q", n, f.sent)
	}
}

// Review P2-1: a newest commit that goes (its branch deleted after a merge) moves the silence's start back; it is still
// the same stall and says nothing again.
func TestACommitThatGoesDoesNotRepeatTheAlarm(t *testing.T) {
	home := betHome(t, "acme-hunt", huntBus, openMilestones, "acme-hunt\n")
	f := &fake{commits: huntCommits()}
	runBets(t, home, f, time.Date(2026, 12, 10, 16, 0, 0, 0, time.Local))
	f.commits["/repos/acme-hunt"] = f.commits["/repos/acme-hunt"][:1] // 13:54 commits gone: the start moves to 13:54 line
	runBets(t, home, f, time.Date(2026, 12, 10, 16, 5, 0, 0, time.Local))
	f.commits["/repos/acme-hunt"] = nil
	runBets(t, home, f, time.Date(2026, 12, 10, 16, 10, 0, 0, time.Local))
	if got := stallLines(f.sent, "acme-hunt:lead"); len(got) != 1 {
		t.Fatalf("one stall, one alarm: %q", got)
	}
}

// No run may see the active spell (the Mac slept through it): a line after the alarm still makes the next stall new.
func TestALineAfterTheAlarmMakesANewStallWithNoRunBetween(t *testing.T) {
	home := betHome(t, "acme-hunt", huntBus, openMilestones, "acme-hunt\n")
	f := &fake{commits: huntCommits()}
	runBets(t, home, f, time.Date(2026, 12, 10, 16, 0, 0, 0, time.Local))
	testutil.Write(t, filepath.Join(home, "bus", "acme-hunt.log"), huntBus+
		"2026-12-10T17:00 INFO acme-hunt:lead -> crius:lead — W3-2 data fetched\n")
	runBets(t, home, f, time.Date(2026, 12, 10, 19, 30, 0, 0, time.Local))
	got := stallLines(f.sent, "acme-hunt:lead")
	if len(got) != 2 || !strings.Contains(got[1], "W3-2 data fetched") {
		t.Fatalf("want a second alarm for the stall after the 17:00 line, got %q", got)
	}
}

// A bet whose live bus is on another machine (<p>.log.remote marks the Mac's log as a stale copy) is not judged from
// that copy: its old lines would make a false stall. It is said once as unread.
func TestABetWhoseBusIsOnAnotherBoxIsNotJudged(t *testing.T) {
	home := betHome(t, "acme-hunt", huntBus, openMilestones, "acme-hunt\n")
	testutil.Write(t, filepath.Join(home, "bus", "acme-hunt.log.remote"), "use ~/bin/bus-post-box (live log is on the Box)\n")
	f := &fake{commits: huntCommits()}
	for _, m := range []int{0, 5, 30, 300, 900} { // 900: past the 12 h window
		runBets(t, home, f, time.Date(2026, 12, 11, 10, 0, 0, 0, time.Local).Add(time.Duration(m)*time.Minute))
	}
	if got := stallLines(f.sent, "acme-hunt:lead"); len(got) != 0 {
		t.Fatalf("a stale copy of a bus on another box was judged: %q", got)
	}
	n := 0
	for _, s := range f.sent {
		if strings.Contains(s, "on another box") && strings.Contains(s, "acme-hunt.log.remote") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("want one line saying acme-hunt's bus is on another box, got: %q", f.sent)
	}
}

// A bet whose live bus is on a box (bets.projects names it, "@box") is judged from that box: its GOAL, its lead's own
// lines on the live bus and its repos there, all read in one call (BetRemote). The Mac's copy of its bus and GOAL is not
// used: here it is a stale copy that would say "active" (or a false stall) forever.
func TestABetOnABoxIsJudgedFromTheBox(t *testing.T) {
	home := betHome(t, "acme-hunt", "", openMilestones, "acme-hunt  @legion  ~/work/hunt  # live on the Legion\n")
	testutil.Write(t, filepath.Join(home, "projects.toml"), "[projects.acme-hunt]\nleads = { lead = \"~/.crius/state/acme-hunt/STATUS.md\" }\nrepos = []\n")
	testutil.Write(t, filepath.Join(home, "bus", "acme-hunt.log"), "2099-01-01T00:00 INFO acme-hunt:lead -> crius:lead — stale copy\n")
	testutil.Write(t, filepath.Join(home, "bus", "acme-hunt.log.remote"), "use ~/bin/bus-post-legion (live log is on the Legion)\n")
	goalText, err := os.ReadFile(filepath.Join(home, "acme-hunt-STATUS.md"))
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(home, "acme-hunt-STATUS.md")) // the GOAL lives on the box only
	var asked []BetRead
	commit := time.Date(2026, 12, 10, 13, 54, 41, 0, time.Local)
	f := &fake{remoteBet: func(host string, r BetRead) (BetFound, error) {
		if host != "legion" {
			return BetFound{}, fmt.Errorf("asked %s", host)
		}
		asked = append(asked, r)
		var c time.Time
		if !commit.After(r.Until) {
			c = commit
		}
		return BetFound{Goals: map[string]string{"~/.crius/state/acme-hunt/STATUS.md": string(goalText)}, Bus: []byte(huntBus), Commit: c}, nil
	}}
	day := func(h, m int) time.Time { return time.Date(2026, 12, 10, h, m, 0, 0, time.Local) }
	runBets(t, home, f, day(15, 54))
	if got := stallLines(f.sent, "acme-hunt:lead"); len(got) != 0 {
		t.Fatalf("flagged before 2 h of silence on the box: %q", got)
	}
	runBets(t, home, f, day(15, 55))
	got := stallLines(f.sent, "acme-hunt:lead")
	if len(got) != 1 || !strings.Contains(got[0], "W3-1 (short new perps from day 2) FAIL") {
		t.Fatalf("want one stall line quoting the lead's last line on the box's bus, got %q; sent: %q", got, f.sent)
	}
	if len(asked) == 0 {
		t.Fatal("the box was never asked")
	}
	r := asked[len(asked)-1]
	if r.Bus != "~/.crius/bus/acme-hunt.log" || !slicesEqual(r.Goals, []string{"~/.crius/state/acme-hunt/STATUS.md"}) ||
		!slicesEqual(r.Repos, []string{"~/work/hunt"}) || !slicesEqual(r.Senders, []string{"acme-hunt:lead", "lead"}) || !r.Until.Equal(day(15, 55)) {
		t.Fatalf("asked the box for the wrong things: %+v", r)
	}
	for _, s := range f.sent {
		if strings.Contains(s, "on another box") {
			t.Fatalf("a bet named with its box must not be said as unjudged: %q", s)
		}
	}
}

func slicesEqual(a, b []string) bool {
	return strings.Join(a, "\x00") == strings.Join(b, "\x00") && len(a) == len(b)
}

// A box that cannot be read (down, slow, a file gone there) is said once while it lasts, never judged as a stall.
func TestABetOnABoxThatCannotBeReadIsSaidOnce(t *testing.T) {
	home := betHome(t, "acme-hunt", "", openMilestones, "acme-hunt @thinkpad\n")
	testutil.Write(t, filepath.Join(home, "projects.toml"), "[projects.acme-hunt]\nleads = { lead = \"~/.crius/state/acme-hunt/STATUS.md\" }\n")
	f := &fake{remoteBet: func(host string, r BetRead) (BetFound, error) {
		return BetFound{}, fmt.Errorf("ssh: connect to host 100.0.0.1 port 22: Operation timed out")
	}}
	at := time.Date(2026, 12, 10, 14, 0, 0, 0, time.Local)
	for i := 0; i <= 30; i++ {
		runBets(t, home, f, at.Add(time.Duration(5*i)*time.Minute))
	}
	n := 0
	for _, s := range f.sent {
		if strings.Contains(s, "stall") && strings.Contains(s, "thinkpad") && strings.Contains(s, "Operation timed out") {
			n++
		}
	}
	if n != 1 || len(stallLines(f.sent, "acme-hunt:lead")) != 0 {
		t.Fatalf("want one line saying the ThinkPad could not be read and no stall, got: %q", f.sent)
	}
}

// A box name the watch does not know is said, not skipped.
func TestABetOnAnUnknownBoxIsSaid(t *testing.T) {
	home := betHome(t, "acme-hunt", huntBus, openMilestones, "acme-hunt @nobox\n")
	f := &fake{commits: huntCommits()}
	at := time.Date(2026, 12, 10, 14, 0, 0, 0, time.Local)
	runBets(t, home, f, at)
	runBets(t, home, f, at.Add(5*time.Minute))
	n := 0
	for _, s := range f.sent {
		if strings.Contains(s, "stall") && strings.Contains(s, `"nobox"`) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("want one line naming the unknown box nobox, got: %q", f.sent)
	}
}

// 12-12: the crius-next lead posts to crius:lead, so its lines land in crius.log, not in crius-next.log. A line FROM the
// lead in any bus log is its own line: it was flagged stalled 2 h while it had posted at 09:01 and 12:11.
func TestALineFromTheLeadOnAnotherBusKeepsABetQuiet(t *testing.T) {
	home := betHome(t, "acme-hunt", huntBus, openMilestones, "acme-hunt\n")
	testutil.Write(t, filepath.Join(home, "bus", "crius.log"),
		"2026-12-10T15:00 INFO crius:ingest -> acme-hunt:lead — someone else's line, not the lead's\n"+
			"2026-12-10T15:30 DONE acme-hunt:lead -> crius:lead — wave 3 W3-2 posted to Crius's bus\n")
	f := &fake{commits: huntCommits()} // last commit 13:54
	runBets(t, home, f, time.Date(2026, 12, 10, 16, 30, 0, 0, time.Local))
	if got := stallLines(f.sent, "acme-hunt:lead"); len(got) != 0 {
		t.Fatalf("a lead that posted on crius.log 60 min ago was flagged: %q", got)
	}
	runBets(t, home, f, time.Date(2026, 12, 10, 17, 31, 0, 0, time.Local))
	got := stallLines(f.sent, "acme-hunt:lead")
	if len(got) != 1 || !strings.Contains(got[0], "W3-2 posted to Crius's bus") {
		t.Fatalf("2 h after its crius.log line it is a stall quoting that line, got %q", got)
	}
}

// synapse:lead 12-11: a DONE at 04:15 ("Idle for the move"), then nothing for 32 h. Said at 06:16, not again inside 6 h,
// again at 12:16 and once more 6 h after that.
func TestASynapseLikeStallIsSaidAgainEvery6hNotEveryRun(t *testing.T) {
	bus := "2026-12-11T04:15 DONE synapse:lead -> crius:lead — Idle for the move: no background job, no open question\n"
	home := betHome(t, "synapse", bus, openMilestones, "synapse\n")
	f := &fake{commits: map[string][]time.Time{"/repos/synapse": {time.Date(2026, 12, 11, 4, 15, 0, 0, time.Local)}}}
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.Local) }
	want := []struct {
		at time.Time
		n  int
	}{{at(11, 6, 16), 1}, {at(11, 6, 21), 1}, {at(11, 12, 15), 1}, {at(11, 12, 16), 2}, {at(11, 12, 21), 2}, {at(11, 18, 16), 3}}
	for _, w := range want {
		runBets(t, home, f, w.at)
		if got := stallLines(f.sent, "synapse:lead"); len(got) != w.n {
			t.Fatalf("at %s: want %d stall line(s), got %d: %q", w.at.Format("01-02 15:04"), w.n, len(got), got)
		}
	}
}
