package wakewatch

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/orzazade/crius/internal/ownerqueue"
	"github.com/orzazade/crius/internal/quota"
	"github.com/orzazade/crius/internal/sessionstate"
)

// CriusThreadFile is the file, under the Crius home, that holds the id of the T3 Code thread Crius runs in (one line,
// e.g. mcp:5bba4b79-…). While it exists Crius has no cmux tab: outbox sends its messages with `t3 thread send`, and the
// checks of a cmux tab titled crius are left out.
func CriusThreadFile(home string) string { return filepath.Join(home, "state", "crius", "t3-thread") }

// CriusThread gives the id in CriusThreadFile; "" with no error when there is no such file. A file that cannot be read,
// or holds no single id (empty, two words, two lines, or a word starting with "-" that t3 would read as a flag), is an
// error: the file says Crius has moved, so its messages must not go to a cmux tab.
func CriusThread(home string) (string, error) {
	path := CriusThreadFile(home)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(b))
	if len(f) != 1 || strings.HasPrefix(f[0], "-") {
		return "", fmt.Errorf("%s holds %q, not one T3 Code thread id", path, strings.TrimSpace(string(b)))
	}
	return f[0], nil
}

// T3Thread is what `t3 thread show --json` tells of a thread: its status ("running", "completed", …), whether a run is
// open (activeRunId), how many requests (an approval or a question) wait on someone, when it last changed, its newest
// assistant message ("" when the messages read hold none), whether a user message came after that reply, and whether
// the owner or Crius settled or archived it (T3's sign that nobody wants more from the thread). Child says T3 started it
// for a parent thread with delegate_task (relationshipToParent "subagent"): T3 hands its result to that parent.
// Background names the thread's own background jobs still running (pendingBackgroundTasks, "<taskId> (<description>)"):
// T3 wakes the thread when one ends. Tasks are the same jobs with their kind. Run names its latest run: a new one is a new
// turn, while Updated also moves with no turn (11-23: T3 moved it 30 min after a run ended). WaitsOnThread says its
// open run is blocked on a wait for another thread (blockedOnThreadWait), so the run may not change for long.
type T3Thread struct {
	Status     string
	Active     bool
	Pending    int
	Updated    time.Time
	LastReply  string
	Unanswered bool
	Settled    bool
	Child      bool
	Background []string
	Tasks      []T3Task
	Run        string
	// WaitsOnThread: the open run waits on another thread (blockedOnThreadWait)
	WaitsOnThread bool
}

// T3Task is one of a thread's background jobs in T3: Child is the thread of a subagent.
type T3Task struct{ ID, Kind, Description, Child string }

// ErrT3NoAnswer marks a t3 call that said nothing in its whole per-call limit: the T3 server hangs, so the check that
// made the call reads no more threads on this run.
var ErrT3NoAnswer = errors.New("t3 gave no answer in time")

// ErrT3BudgetSpent marks a read not made, or cut short, because slow t3 answers used up the run's time for t3. It is no
// hang, but that time is gone, so the check reads no more threads on this run either.
var ErrT3BudgetSpent = errors.New("not read on this run: slow t3 answers used up the run's time for t3")

// t3Stop says why a check reads no more threads on this run after a read failed with err, or "" when it reads on.
func t3Stop(err error) string {
	switch {
	case errors.Is(err, ErrT3BudgetSpent):
		return "not read: slow t3 answers used up this run's time for t3"
	case errors.Is(err, ErrT3NoAnswer):
		return "not read: t3 gave no answer for an earlier thread on this run"
	}
	return ""
}

const (
	t3IdleAfter = 10 * time.Minute // a thread whose last reply ends on neither ⏳ nor ❓ (✅ or none), or that waits on a request
	t3WaitAfter = 45 * time.Minute // a thread whose last reply ends on ⏳, with no bus line from its role in that time
	t3Tail      = 80               // how much of the last reply the alert quotes, in characters
	// t3StallAfter: a thread whose run is open, with no open request, and that has not changed in that time is a hung turn.
	// T3 moves updatedAt at each step of a run, not while one command or foreground subagent runs (11-29: it stayed at a
	// 70 s command's start), so the limit sits above the longest job a turn runs in the foreground (heavy.ts stops a job
	// at 60 min); the 11-26 hang lasted 2h40.
	t3StallAfter = 90 * time.Minute
)

// RoleThread is roleThread, for outbox: crius-say and crius-send find a role's thread as this watch does.
func RoleThread(home string, r sessionstate.State) string { return roleThread(home, r) }

// roleThread gives the T3 Code thread the role's current session runs in: from that session's own file, which crius-hook
// rewrites on every event, else from the role's file (as bus-post reads it); "" when it runs in none.
func roleThread(home string, r sessionstate.State) string {
	if cur, err := sessionstate.Read(filepath.Join(home, "sessions"), r.SessionID); err == nil && cur.Thread != "" {
		return cur.Thread
	}
	return r.Thread
}

// newestThread gives the T3 Code thread of the role's newest session, "" when that session runs in none (a cmux tab).
// The sessions are the role's current one (with roleThread's thread) and each one crius-hook filed under project:role
// (states), dated by their latest event. A role whose sessions moved to a new thread may still name an old one in its
// file (11-17: cortex:lead); an older session never speaks for the role, so one moved back to a tab is not watched here.
// A session crius-spawn -close or -fresh closed (any id in the mark) never speaks for the role either while the role's file names another one (11-20:
// axi qa-2's closed claude kept running after a new session started, so its thread was the newest and woke Crius as
// idle). When the role's file names the closed session, the whole role is closed: the callers deal with that.
func newestThread(home, project, role string, r sessionstate.State, states []sessionstate.State) string {
	type seen struct {
		thread string
		at     time.Time
	}
	// an unreadable mark closes nothing here; t3Idle and the dead-role check read it again and fail loud on it
	closed, _ := sessionstate.ClosedSessions(filepath.Join(home, "roles"), project, role)
	by := map[string]seen{}
	for _, s := range states {
		if s.Project == project && s.Role == role && (!slices.Contains(closed, s.SessionID) || s.SessionID == r.SessionID) {
			by[s.SessionID] = seen{s.Thread, s.Time}
		}
	}
	cur := seen{roleThread(home, r), r.Time} // the role's file is dated when it was filed
	if o, ok := by[r.SessionID]; ok {
		cur.at = o.at // the session's own file, rewritten on every event
	} else if c, err := sessionstate.Read(filepath.Join(home, "sessions"), r.SessionID); err == nil && !c.Time.IsZero() {
		cur.at = c.Time
	}
	by[r.SessionID] = cur
	var newest, best string
	var at time.Time
	for sid, s := range by {
		if newest == "" || s.at.After(at) || s.at.Equal(at) && sid < newest {
			newest, best, at = sid, s.thread, s.at
		}
	}
	return best
}

// t3Idle wakes Crius for each team member that runs as a T3 Code thread and has stopped while it still owes work
// (11-15: AXI api-split, ms-flow and qa sat idle 13 to 50 min, found by hand at 04:05 and 05:48; nothing watched a
// thread). It looks at each open role of a watched team whose newest session runs in a thread other than Crius's own,
// and leaves out, as the tab check does, a parked role, a lead whose goal is finished, and a role whose WAIT on the bus
// still runs, and a thread settled or archived in T3: the owner or Crius is done with it (11-17: an old Cortex lead
// thread, settled 13 h before, woke Crius as idle 758 min). A thread with no open run is idle since its last update (or since the line that unparked it or ended its
// WAIT, when later). It wakes Crius when:
//   - a request (an approval or a question) has waited on someone for over t3IdleAfter;
//   - a message to it after its last reply has no answer, after t3IdleAfter;
//   - its last reply's newest status emoji (RULES §3.5) is ⏳, its own named job, and neither the thread nor a bus line
//     from the role has moved for over t3WaitAfter, unless it is waiting: a background job of its own runs in T3
//     (pendingBackgroundTasks; T3 wakes it when the job ends), or a bus waiter runs under its claude and an item it named
//     is in flight, or its own background job runs under its claude (waitingOn). Either wakes Crius once past
//     t3WaitingFor, naming the job or the item; or it is idle on purpose (a bus waiter runs and it said it has no work
//     or named what it waits for), said once as IDLE, never as a job that may be gone;
//   - it is anything but ❓ (which waits on the owner), after t3IdleAfter.
//
// The key holds the idle spell's start, and Run says it once (Typed): one wake per idle spell. A role that cannot be
// read, or a thread t3 cannot show, is a loud "failed to look" alert of its own, said every 20 min while it lasts.
// A thread in prompted waits on a permission prompt stuckPrompts watches: its open requests are left to that check.
//
// A role wakewatch-projects names as a builder (readBuilders) is judged, once its run has ended, by what runs
// (builderLook.verdict), whatever its reply or a WAIT line says, once per stretch (builderSpell). Parked, closed and settled
// ones and one on an open request are treated as above; the marks, the 45 min, the WAIT and the other holds are not for it.
func t3Idle(d Deps, st *state, ss []Session, sesErr error, watch projects, park parked, prompted map[string]bool, sa *screenAsks) [][2]string {
	return t3Threads(d, st, ss, sesErr, watch, park, prompted, true, sa)
}

// t3Threads is t3Idle. mac false leaves out the Mac's threads and reads only those of RemoteThreadsFile (T3RemoteDry).
//
// A thread with an open run and no open request that has not changed for over t3StallAfter is a hung turn (11-26: the
// Quotes lead sat 2h40 inside one az command, found by hand): one STALL wake per stall, keyed on its last change. A
// builder's open run is left alone: it is busy while in a turn, as builderLook judges it.
//
// A role of RemoteThreadsFile runs as a thread on another machine (11-29: the Quotes lead on the Legion sat idle 12:31 to
// 14:05 and nothing woke Crius: only the Mac's threads were read). Its thread is read there (d.RemoteThread) and judged
// by the same rules, with no role file: the line names the thread, and removing the line ends the watch. It is never
// judged as a builder (its processes run on that machine). A machine whose t3 gives no answer is not read again on this
// run; the Mac and the other machines still are.
//
// A thread whose last reply asks the owner (ownerqueue.Asks), not running and on no open request, goes to sa as a lead
// tab's ask does: the owner queue gets a row once it is 10 min old (12-05: m1 on the Legion asked the owner two
// questions only in its reply, and no row was made). A WAIT on the bus keeps its idle alerts quiet, not that ask. A
// role that is no lead asks the owner only with ❓; a builder asks its lead, never the owner: its reply is not noted.
func t3Threads(d Deps, st *state, ss []Session, sesErr error, watch projects, park parked, prompted map[string]bool, mac bool, sa *screenAsks) [][2]string {
	if d.Thread == nil && mac {
		return nil
	}
	dir := filepath.Join(d.Home, "roles")
	var files []string
	var out [][2]string
	var crius string
	if mac {
		var err error
		if files, err = filepath.Glob(filepath.Join(dir, "*.json")); err != nil {
			return [][2]string{{"t3-failed", "the T3 thread idle check failed to look: " + err.Error()}}
		}
		if crius, err = CriusThread(d.Home); err != nil {
			out = append(out, [2]string{"t3-failed", "the T3 thread idle check failed to look: " + err.Error()})
		}
	}
	var down accountsDown
	var done map[string]bool  // read once a thread is idle
	var leads map[string]bool // projects.toml's lead roles, read once a thread asks without ❓; none when it cannot be read
	isLead := func(who string) bool {
		if leads == nil {
			_, _, _, leads, _ = finishedLeads(d.Home)
		}
		return leads[strings.ToLower(who)]
	}
	var procs []Proc // read once a role on ⏳ is quiet too long (waitingOn)
	var procErr error
	procsRead := false
	readProcs := func() ([]Proc, error) {
		if !procsRead {
			procsRead = true
			if d.Procs == nil {
				procErr = errors.New("no process list to read")
			} else {
				procs, procErr = d.Procs()
			}
		}
		return procs, procErr
	}
	// a box's processes (RemoteProcs), read once per box on a run when one of its threads on ⏳ is quiet too long
	readBox := boxReader(d)
	var states []sessionstate.State
	statesRead := false
	stop := "" // why no more threads are read on this run
	builders, gone := st.knownBuilders(d.Home)
	if mac {
		out = append(out, gone...)
	}
	seen := map[string]bool{} // the builders found
	child := func(id string) (T3Thread, error) {
		if stop != "" {
			return T3Thread{}, errors.New(stop)
		}
		c, err := d.Thread(id)
		stop = t3Stop(err)
		return c, err
	}
	// judge says what th, the thread id of project:role, needs. host is the machine it runs on ("" the Mac) and read reads
	// another thread there; r is the role's file (none for a thread on another machine: Config names the machine);
	// builder: judged by what runs (readBuilders); unparked and w as parkedOnBus and waitOnBus gave them.
	judge := func(project, role, id, host string, read func(string) (T3Thread, error), r sessionstate.State, builder bool,
		unparked time.Time, w waitState, th T3Thread) {
		who := project + ":" + role
		place := id
		if host != "" {
			place = id + " on " + host
		}
		name := fmt.Sprintf("%s · %s (T3 thread %s)", project, role, place)
		failed := func(why string) {
			out = append(out, [2]string{"t3-failed:" + who, fmt.Sprintf("the T3 thread idle check failed to look at %s · %s: %s", project, role, why)})
		}
		if th.Settled || finishedChild(th) && !builder {
			return
		}
		// a message after the reply (the owner's answer in the thread, a Crius click) answers it; a role that is no lead
		// asks the owner only with ❓, "blocked on the owner": a bare question or label from it is for its lead (review of
		// f4abef6, P2-1 and P2-2)
		if reply := strings.TrimSpace(th.LastReply); !builder && th.Status != "running" && !th.Active && th.Pending == 0 &&
			!th.Unanswered && !billingStop(reply) && (ownerqueue.Status(reply) == "❓" || ownerqueue.Asks(reply) && isLead(who)) {
			box := host
			if box == "" {
				box = "mac"
			}
			// keyed as a tab's ask is, "<where>:<what>": the thread's next ask rewrites its row
			sa.noteReply(d, who, "t3:"+box+":"+id+":"+hash(th.LastReply), reply, th.Updated)
		}
		if w.silent && !builder { // its WAIT runs: quiet, but its ask is noted above (as a tab's with its WAIT)
			return
		}
		if (th.Status == "running" || th.Active) && th.Pending == 0 {
			// keyed on the last change: once per stall; a permission prompt is stuckPrompts' to say; a builder in a turn is
			// busy (builderLook: it is judged by what runs once its run ends)
			if d.Now.Sub(th.Updated) <= t3StallAfter || prompted[id] || builder {
				return
			}
			moved, why := th.Updated, "a long foreground command looks the same"
			if th.WaitsOnThread { // it waits on a child thread: the child's own steps are its progress
				why = "it is blocked on a wait for another thread"
				for _, t := range th.Tasks {
					if t.Child == "" {
						continue
					}
					if c, err := read(t.Child); err == nil && c.Updated.After(moved) {
						moved = c.Updated // a child that cannot be read moves nothing: the stall is said with the wait named
					}
				}
			}
			if quiet := d.Now.Sub(moved); quiet > t3StallAfter {
				out = append(out, [2]string{"t3idle:" + who + ":" + id + ":run:" + moved.UTC().Format(time.RFC3339Nano),
					fmt.Sprintf("STALL %s thread %s: run open, no change for %d min (%s). %s", who, place, int(quiet.Minutes()), why, t3Reply(th))})
			}
			return
		}
		if th.Pending > 0 && prompted[id] {
			return
		}
		if billingStop(th.LastReply) { // the account's failure, not the thread's: one line per account below
			down.add(r.Config, name, th)
			return
		}
		if builder && th.Pending == 0 {
			if notStarted[th.Status] { // an open run has no idle stretch yet
				if n := d.Now.Sub(th.Updated); n > t3UnknownAfter {
					out = append(out, [2]string{"t3idle:" + who + ":" + id + ":" + th.Status + ":" + th.Run, fmt.Sprintf(
						"%s has a run %s for %d min that has not started. %s", name, th.Status, int(n.Minutes()), t3Reply(th))})
				}
				return
			}
			sp, key := st.builderSpell(strings.ToLower(who), id, th, unparked)
			idle := d.Now.Sub(sp.Since)
			if idle <= t3IdleAfter {
				return
			}
			look := builderLook{sesErr: sesErr, procs: readProcs, thread: child, now: d.Now, jobs: sp.Jobs,
				pids: func(id string) map[int]bool { return threadPids(ss, states, d.Home, id, r) }}
			v, what := look.verdict(id, th, 0)
			if says := builderSays(name, th, idle, v, what, t3Reply(th)); says != "" {
				out = append(out, [2]string{key, says})
			}
			return
		}
		from := th.Updated
		for _, t := range []time.Time{unparked, w.from} { // a line that unparked it or ended its WAIT starts the spell afresh
			if t.After(from) {
				from = t
			}
		}
		if d.Now.Sub(from) <= t3IdleAfter {
			return
		}
		if done == nil {
			done, _, _, _, _ = finishedLeads(d.Home) // with no projects.toml no lead is known to be finished: it is checked
		}
		if done[strings.ToLower(who)] {
			return
		}
		tail := t3Reply(th)
		key := "t3idle:" + who + ":" + id + ":" + from.UTC().Format(time.RFC3339Nano)
		idle := int(d.Now.Sub(from).Minutes())
		switch mark := statusMark(th.LastReply); {
		case th.Pending > 0:
			out = append(out, [2]string{key, fmt.Sprintf("%s waits on %d open request(s), an approval or a question, idle %d min. %s", name, th.Pending, idle, tail)})
		case th.Unanswered:
			out = append(out, [2]string{key, fmt.Sprintf("%s is idle %d min: not running, and a message to it after its last reply has no answer. %s", name, idle, tail)})
		case mark == "❓":
		case mark == "⏳":
			last, _, err := lastFrom(d.Home, who, "", d.Now)
			if err != nil {
				failed("its bus: " + err.Error())
				return
			}
			moved := from
			if last.After(moved) {
				moved = last
			}
			quiet := d.Now.Sub(moved)
			if quiet <= t3WaitAfter {
				return
			}
			// 11-20: axi qa and qa-2 woke Crius 4 times as "job may be gone" while T3 ran their job. A task T3 still lists after
			// its process died (a T3 restart) moves the alert from 45 min to t3WaitingFor, which names it.
			if len(th.Background) > 0 {
				if quiet > t3WaitingFor {
					out = append(out, [2]string{key, fmt.Sprintf("%s is idle %d min after a ⏳ reply, WAITING ON its own T3 background job(s) %s, "+
						"and no bus line from it for %d min: over %d h, so check that the job still moves. %s",
						name, idle, strings.Join(th.Background, ", "), int(quiet.Minutes()), int(t3WaitingFor.Hours()), tail)})
				}
				return
			}
			var h waitHold
			var why string
			if host == "" {
				h, why, _ = waitingOn(d, readProcs, ss, sesErr, states, who, r.SessionID, th.LastReply, from)
			} else { // 12-05: quotes:m1's job and waiter ran on the Legion, where the Mac's process list does not reach
				var err error
				if h, why, err = boxHold(d, readBox, host, id, who, th.LastReply, from); err != nil {
					failed(err.Error()) // never a hold, and never a "job may be gone" guess
					return
				}
			}
			switch {
			case why == "" && h.purpose != "": // idle on purpose: said once per thread and purpose (Typed keeps it window+resend), not per spell
				out = append(out, [2]string{"t3idle:" + who + ":" + id + ":on-purpose:" + h.purpose, fmt.Sprintf(
					"%s is IDLE, waiting on purpose: %q, with its bus waiter %s live; idle %d min after a ⏳ reply, no bus line from it for %d min. %s",
					name, h.purpose, h.waiter, idle, int(quiet.Minutes()), tail)})
			case why == "" && quiet <= t3WaitingFor: // waiting on an item in flight or its bus, its waiter armed: not idle yet
			case why == "" && h.item == "":
				out = append(out, [2]string{key, fmt.Sprintf("%s is idle %d min after a ⏳ reply, WAITING ON ITS BUS (%s) with its bus waiter %s live, "+
					"and no bus line from it for %d min: over %d h, so check that its waiter still wakes it. %s",
					name, idle, h.onBusText(), h.waiter, int(quiet.Minutes()), int(t3WaitingFor.Hours()), tail)})
			case why == "":
				live := " with its bus waiter " + h.waiter + " live"
				if h.waiter == "" { // a box job alone holds it
					live = ""
				}
				out = append(out, [2]string{key, fmt.Sprintf("%s is idle %d min after a ⏳ reply, WAITING ON %s (%s)%s, "+
					"and no bus line from it for %d min: over %d h, so check that %s still moves. %s",
					name, idle, h.item, h.by, live, int(quiet.Minutes()), int(t3WaitingFor.Hours()), h.item, tail)})
			default:
				out = append(out, [2]string{key, fmt.Sprintf("%s is idle %d min after a ⏳ reply, with no bus line from it for %d min: its job may be gone. Not held as waiting: %s. %s",
					name, idle, int(quiet.Minutes()), why, tail)})
			}
		default:
			out = append(out, [2]string{key, fmt.Sprintf("%s is idle %d min: not running, and its last reply ends on %s, not ⏳ or ❓. %s", name, idle, markName(mark), tail)})
		}
	}
	for _, f := range files {
		project, role, _ := strings.Cut(strings.TrimSuffix(filepath.Base(f), ".json"), ".")
		who := project + ":" + role
		if !watch.has(project) || park.has(who, project) {
			continue
		}
		builder := builders[strings.ToLower(who)]
		failed := func(why string) {
			out = append(out, [2]string{"t3-failed:" + who, fmt.Sprintf("the T3 thread idle check failed to look at %s · %s: %s", project, role, why)})
		}
		r, err := sessionstate.ReadRole(dir, project, role)
		if err != nil {
			seen[strings.ToLower(who)] = true
			failed(err.Error())
			continue
		}
		if !statesRead { // its errors are readHooks' "states-failed" alert; the roles' own files still name a thread each
			if d.States != nil {
				states, _ = d.States()
			}
			statesRead = true
		}
		closed, closedErr := sessionstate.IsClosed(dir, project, role, r.SessionID)
		id := newestThread(d.Home, project, role, r, states)
		seen[strings.ToLower(who)] = id != "" && id != crius || closed
		if id == "" || id == crius {
			continue
		}
		if closedErr != nil {
			failed(closedErr.Error())
			continue
		} else if closed {
			continue
		}
		p, unparked, err := parkedOnBus(d.Home, who, d.Now)
		if err != nil {
			failed("its bus: " + err.Error())
			continue
		} else if p {
			continue
		}
		w, err := waitOnBus(d.Home, who, d.Now)
		if err != nil {
			failed("its bus: " + err.Error())
			continue
		} // a WAIT that runs (11-15: ms-flow's on an event, 12 h) keeps judge quiet, but its ask is still read
		if stop != "" {
			failed(stop)
			continue
		}
		th, err := d.Thread(id)
		if err != nil {
			if stop = t3Stop(err); errors.Is(err, ErrT3BudgetSpent) {
				failed(fmt.Sprintf("thread %s: %v", id, err)) // the thread is not at fault: no hint to close its role
			} else {
				failed(fmt.Sprintf("thread %s: %v; what it asks the owner is not known (if the role ended on purpose: crius-spawn -close %s %s)", id, err, project, role))
			}
			continue
		}
		judge(project, role, id, "", child, r, builder, unparked, w, th)
	}
	rem := t3Remote(d, watch, park, seen, judge) // its own call first: judge adds to out as it goes
	out = append(append(out, rem...), down.alerts(d.Home)...)
	if !mac { // the Mac's builders were not looked for
		return out
	}
	return append(out, missingBuilders(builders, seen, watch, park)...)
}

// t3Remote reads each role of RemoteThreadsFile whose team is watched and not parked on its machine and hands it to
// judge, as t3Threads does a role on the Mac; seen gets each role looked at. A line it cannot use, and a read that
// failed, are loud (said on the second run in a row, as every t3-failed look: lookMisses).
func t3Remote(d Deps, watch projects, park parked, seen map[string]bool,
	judge func(project, role, id, host string, read func(string) (T3Thread, error), r sessionstate.State, builder bool,
		unparked time.Time, w waitState, th T3Thread)) [][2]string {
	var out [][2]string
	remote, bad, err := remoteThreads(d.Home)
	if err != nil {
		out = append(out, [2]string{"t3-failed:remote", "the T3 thread idle check failed to look at the threads on other machines: " + err.Error()})
	}
	for _, b := range bad {
		out = append(out, [2]string{"t3-failed:remote:" + b, "the T3 thread idle check failed to look at " + b})
	}
	hung := map[string]string{} // machine -> why its threads are not read again on this run
	for _, x := range remote {
		who := x.project + ":" + x.role
		if !watch.has(x.project) || park.has(who, x.project) {
			continue
		}
		seen[strings.ToLower(who)] = true
		place := x.id + " on " + x.host
		failed := func(why string) {
			out = append(out, [2]string{"t3-failed:" + who, fmt.Sprintf("the T3 thread idle check failed to look at %s · %s: %s", x.project, x.role, why)})
		}
		if d.RemoteThread == nil {
			failed("this run cannot read threads on other machines")
			continue
		}
		p, unparked, err := parkedOnBus(d.Home, who, d.Now)
		if err != nil {
			failed("its bus: " + err.Error())
			continue
		} else if p {
			continue
		}
		w, err := waitOnBus(d.Home, who, d.Now)
		if err != nil {
			failed("its bus: " + err.Error())
			continue
		} // a WAIT that runs keeps judge quiet, but its ask is still read
		read := func(id string) (T3Thread, error) {
			if why := hung[x.host]; why != "" {
				return T3Thread{}, errors.New(why)
			}
			th, err := d.RemoteThread(x.host, id)
			if errors.Is(err, ErrT3NoAnswer) {
				hung[x.host] = "not read: t3 on " + x.host + " gave no answer for an earlier thread there on this run"
			}
			return th, err
		}
		th, err := read(x.id)
		if err != nil {
			failed(fmt.Sprintf("thread %s: %v; what it asks the owner is not known (if the role ended on purpose: remove its line from %s)", place, err, RemoteThreadsFile(d.Home)))
			continue
		}
		// no role file: the machine stands in for its config folder, so a billing failure there is one ACCOUNT-DOWN line
		judge(x.project, x.role, x.id, x.host, read, sessionstate.State{Config: x.host}, false, unparked, w, th)
	}
	return out
}

// T3RemoteDry runs the check of the threads on other machines once and sends and keeps nothing: for each line of
// RemoteThreadsFile, what that machine's t3 said of its thread, why it was not read, or that the role was left out (its
// team not watched or parked), then each line the check raises now (Run says each once per spell, and a
// failed look only on its second run in a row; this shows it every time). failed: a line or a read failed, so the check
// did not look at everything.
func T3RemoteDry(d Deps) (lines []string, failed bool) {
	watch, wa := watched(d.Home)
	park, pa := readParked(d.Home)
	read, seen := d.RemoteThread, map[string]bool{}
	readBox := boxReader(d) // one ps per box for the dry lines and the check below
	d.RemoteProcs = readBox
	whoOf := map[string]string{}                         // "host id" -> project:role
	if rs, _, err := remoteThreads(d.Home); err == nil { // a failure is said below
		for _, r := range rs {
			whoOf[r.host+" "+r.id] = r.project + ":" + r.role
		}
	}
	if read != nil {
		d.RemoteThread = func(host, id string) (T3Thread, error) {
			seen[host+" "+id] = true
			th, err := read(host, id)
			if err != nil {
				lines = append(lines, fmt.Sprintf("%s on %s: not read: %v", id, host, err))
				return th, err
			}
			run := "no open run"
			if th.Active {
				run = "run open"
			}
			lines = append(lines, fmt.Sprintf("%s on %s: status %s, %s, %d open request(s), %d background job(s), last change %s (%d min ago). %s",
				id, host, th.Status, run, th.Pending, len(th.Background), th.Updated.Local().Format("2006-01-02 15:04"),
				int(d.Now.Sub(th.Updated).Minutes()), t3Reply(th)))
			if statusMark(th.LastReply) == "⏳" && !th.Active && th.Status != "running" {
				l, bad := boxHoldLine(d, readBox, host, id, whoOf[host+" "+id], th)
				lines = append(lines, l)
				failed = failed || bad
			}
			return th, nil
		}
	}
	var sa screenAsks
	out := t3Threads(d, &state{}, nil, nil, watch, park, nil, false, &sa)
	out = append(append(out, wa...), pa...)
	for _, a := range sa.asks { // what Run would hand the queue (held there if the same turn posted it as NEED-OWNER or GOAL)
		lines = append(lines, fmt.Sprintf("owner queue: %s asks the owner: %s", a.Lead, askLine(a.Text)))
	}
	roles, bad, err := remoteThreads(d.Home) // a failure here is in out already
	for _, r := range roles {
		if !seen[r.host+" "+r.id] {
			lines = append(lines, fmt.Sprintf("%s:%s %s on %s: not read (team not watched, parked, or its machine hung)", r.project, r.role, r.id, r.host))
		}
	}
	if len(roles) == 0 && len(bad) == 0 && err == nil {
		lines = append(lines, "no thread on another machine is named in "+RemoteThreadsFile(d.Home))
	}
	for _, a := range out {
		lines = append(lines, "would say: "+a[1])
		failed = failed || strings.HasPrefix(a[0], "t3-failed")
	}
	if len(out) == 0 {
		lines = append(lines, "would say: nothing")
	}
	return lines, failed
}

// RemoteThreadsFile is the file, under the Crius home, that names each role that runs as a T3 Code thread on another
// machine: one line per role, "<project:role> <machine> <thread id>", the machine a host of Remotes; "#" starts a
// comment. t3Idle reads each such thread there. Remove a role's line when it ends.
func RemoteThreadsFile(home string) string { return filepath.Join(home, "state", "t3-remote-threads") }

// remoteRole is one line of RemoteThreadsFile: a role whose thread runs on another machine.
type remoteRole struct{ project, role, host, id string }

// RemoteRole is the machine and thread RemoteThreadsFile names for project:role, "" when it names none. A line the file
// cannot use that names the role is an error: the role may run there.
func RemoteRole(home, project, role string) (host, id string, err error) {
	roles, bad, err := remoteThreads(home)
	if err != nil {
		return "", "", err
	}
	for _, r := range roles {
		if strings.EqualFold(r.project, project) && strings.EqualFold(r.role, role) {
			return r.host, r.id, nil
		}
	}
	// each bad line quotes its text, which opens with its project:role word: ("team:dev legion …")
	key := strings.ToLower(strconv.Quote(project + ":" + role))
	key = key[:len(key)-1]
	for _, b := range bad {
		lb := strings.ToLower(b)
		if strings.Contains(lb, "("+key+" ") || strings.Contains(lb, "("+key+`\t`) || strings.Contains(lb, "("+key+`")`) {
			return "", "", fmt.Errorf("%s names %s:%s on a line it cannot use: %s", RemoteThreadsFile(home), project, role, b)
		}
	}
	return "", "", nil
}

// RunBroke says a thread status is that of a run that did not end well ("failed", "interrupted", "cancelled"): nothing
// goes on with it, so a message it left with no reply waits for no turn.
func RunBroke(status string) bool { return brokenRun[status] }

// threadID is a T3 Code thread id that goes into a remote shell line as it is (mcp:0ea2a85e-…).
var threadID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:._-]*$`)

// roleName is a project or role name: it names bus and role files, so it holds no "/" and starts with no ".".
var roleName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// remoteThreads reads RemoteThreadsFile: none with no error when there is no such file. Each line it cannot use (not
// three words, no project:role, a role named twice, a machine not in Remotes, or an id a shell could misread) is named
// in bad, with its number and text, and the other lines are still used.
func remoteThreads(home string) (roles []remoteRole, bad []string, err error) {
	path := RemoteThreadsFile(home)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{} // project:role named so far
	for i, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		why := ""
		project, role, _ := strings.Cut(f[0], ":")
		switch {
		case len(f) != 3:
			why = "want <project:role> <machine> <thread id>"
		case !roleName.MatchString(project) || !roleName.MatchString(role):
			why = "no project:role (letters, digits, . _ -)"
		case seen[strings.ToLower(f[0])]:
			why = f[0] + " is named on an earlier line too"
		case Remotes[f[1]] == remote{}:
			why = fmt.Sprintf("machine %q is not one of the machines the watch reaches", f[1])
		case !threadID.MatchString(f[2]):
			why = fmt.Sprintf("thread id %q has a character a shell could misread", f[2])
		}
		if why != "" {
			bad = append(bad, fmt.Sprintf("line %d of %s (%q): %s", i+1, path, strings.TrimSpace(line), why))
			continue
		}
		seen[strings.ToLower(f[0])] = true
		roles = append(roles, remoteRole{project, role, f[1], f[2]})
	}
	return roles, bad, nil
}

// T3Remote is the shell line that prints `t3 thread show --json` of thread id on a remote machine. It runs the t3 of the
// machine's one running `t3 serve`, with that server's data folder (T3ServeHome): the server is the source of truth, and
// a t3 run with another data folder finds no server. No server, or two, exits 69 and says so. id is checked by threadID
// first.
func T3Remote(id string) string {
	return T3ServeFind + `[ "$n" = 1 ] || { echo "want one running t3 serve here, found $n" >&2; exit 69; }; ` +
		T3ServeHome + `"$b" thread show --base-dir "$d" --json --messages ` + T3Messages + ` ` + id
}

// T3ServeFind is the shell that finds this user's running `t3 serve` processes on a box: l gets their lines (pid, then
// the command line) and n how many there are.
const T3ServeFind = `l=$(ps -o pid=,args= -u "$(id -u)" | awk '$3=="serve" && $2 ~ /(^|\/)t3$/'); n=$(printf '%s\n' "$l" | grep -c .); `

// T3ServeHome is the shell that, with l holding one line of T3ServeFind, sets b to that server's t3 and d to its data
// folder: its --base-dir (either form), else T3CODE_HOME in its environment, else ~/.t3. 12-05: `t3 up --connect` runs
// T3 as the systemd service t3code, whose `t3 serve` has no --base-dir and finds /home/crius/t3/home only through
// T3CODE_HOME; reading ~/.t3 there found no store. Each guess it cannot settle exits 69, since ~/.t3 can hold a stale
// store (the Legion's did): an environment it cannot read or that reads empty (a live process always has one; a dying
// one reads empty), two different T3CODE_HOME values, or a folder that is not an absolute path (it would resolve
// against this shell's folder, not the server's).
const T3ServeHome = `set -f; set -- $l; set +f; p=$1; b=$2; d=; while [ $# -gt 0 ]; do case $1 in --base-dir) d=$2;; --base-dir=*) d=${1#*=};; esac; shift; done; ` +
	`if [ -z "$d" ]; then e=$(tr '\0' '\n' < /proc/$p/environ) && [ -n "$e" ] || { echo "cannot read /proc/$p/environ of the running t3 serve" >&2; exit 69; }; ` +
	`d=$(printf '%s\n' "$e" | sed -n 's/^T3CODE_HOME=//p' | sort -u); ` +
	`[ "$(printf '%s\n' "$d" | grep -c .)" -le 1 ] || { echo "the running t3 serve has more than one T3CODE_HOME:" $d >&2; exit 69; }; d=${d:-$HOME/.t3}; fi; ` +
	`case $d in /*) ;; *) echo "the running t3 serve's data folder $d is not an absolute path" >&2; exit 69;; esac; `

// T3Messages is how many of a thread's latest messages are read to find its last reply: a reply comes as several
// assistant messages, and a message sent to the thread may follow it.
const T3Messages = "10"

// billingRe is the reply of a thread whose account cannot run: its subscription is unpaid (11-25: max3, payment past due).
var billingRe = regexp.MustCompile(`(?i)payment (is )?past due|can.?t use your Claude subscription`)

// billingStop says a reply is the billing failure itself, not a reply of the role that quotes it: a role's own reply
// ends on a status mark (RULES §3.5); the CLI's error has none.
func billingStop(reply string) bool {
	return billingRe.MatchString(reply) && statusMark(reply) == ""
}

// billingWords quotes the reply from its billing words on, at most 160 characters, white space folded.
func billingWords(reply string) string {
	r := []rune(strings.Join(strings.Fields(reply[billingRe.FindStringIndex(reply)[0]:]), " "))
	return string(r[:min(len(r), 160)])
}

// accountsDown gathers the threads that stopped on a billing failure, by the config folder their role runs under.
// FU-WAKEWATCH-BILLING (11-25 02:0x): 4 AXI threads on max3 woke Crius 4 times for one unpaid account.
type accountsDown map[string]*downAccount

type downAccount struct {
	names []string
	reply string
}

func (a *accountsDown) add(config, name string, th T3Thread) {
	if *a == nil {
		*a = accountsDown{}
	}
	x := (*a)[config]
	if x == nil {
		x = &downAccount{reply: th.LastReply}
		(*a)[config] = x
	}
	x.names = append(x.names, name)
}

// alerts gives one ACCOUNT-DOWN line per account, keyed by its folder alone: a thread that joins, moves or closes adds no
// line; Run says it again after window+resend while it lasts.
func (a accountsDown) alerts(home string) [][2]string {
	as, _ := quota.LoadAccounts(home) // the name is only a label: with no file the folder names the account
	var out [][2]string
	for _, config := range slices.Sorted(maps.Keys(a)) {
		x := a[config]
		acct := config
		if config == "" {
			acct = "an unknown config folder (its role file names none)"
		} else if row := as.Dir(config); row != nil {
			acct = row.Name + " (" + config + ")"
		}
		slices.Sort(x.names)
		out = append(out, [2]string{"t3idle:account-down:" + config, fmt.Sprintf(
			"ACCOUNT-DOWN %s: %d T3 thread(s) on it stopped on a billing failure (%q): %s. Its subscription cannot run: move its roles to an "+
				"account that can (crius-spawn -move <project> <role>) or close them, and take its row out of accounts.toml until it is paid. %s",
			acct, len(x.names), billingWords(x.reply), strings.Join(x.names, "; "), t3Reply(T3Thread{LastReply: x.reply}))})
	}
	return out
}

// t3Reply quotes the end of a thread's last reply for an alert.
func t3Reply(th T3Thread) string {
	reply := []rune(strings.Join(strings.Fields(th.LastReply), " "))
	if len(reply) == 0 {
		return "No reply in its latest messages."
	}
	return "Last reply: " + string(reply[max(0, len(reply)-t3Tail):])
}

// finishedChild says th is a child T3 started for a parent thread with delegate_task, whose run completed and that asks
// nothing: T3 handed its result to the parent, which follows it up, so the child is done, not idle (11-20 00:1x: the
// night delegate crius-runlog woke Crius as idle 13 min on its closing ✅). A child still running, one whose run failed,
// was interrupted or cancelled, one with an open request or an unanswered message, one with no reply in the messages
// read, and one that ends on ❓ or ⏳ is checked as any thread. A parent that is gone or settled no longer follows the
// result up; that is the parent's own idle check, not the child's.
func finishedChild(th T3Thread) bool {
	mark := statusMark(th.LastReply)
	return th.Child && th.Status == "completed" && !th.Active && th.Pending == 0 && !th.Unanswered &&
		strings.TrimSpace(th.LastReply) != "" && mark != "❓" && mark != "⏳"
}

// markName names the status mark a reply ends on for an alert: the mark, or "no status mark".
func markName(mark string) string {
	if mark == "" {
		return "no status mark"
	}
	return mark
}

// statusMark gives the newest of ❓, ✅ and ⏳ in text, "" when it has none.
func statusMark(text string) string {
	j := strings.LastIndexAny(text, "❓✅⏳")
	if j < 0 {
		return ""
	}
	r, _ := utf8.DecodeRuneInString(text[j:])
	return string(r)
}

// NewestThread is newestThread for crius-spawn: -resume and -move go to the thread wakewatch watches for the role.
func NewestThread(home, project, role string, r sessionstate.State, states []sessionstate.State) string {
	return newestThread(home, project, role, r, states)
}

// boxReader reads a box's process list with d.RemoteProcs at most once per box: the list, or why it could not.
func boxReader(d Deps) func(host string) ([]Proc, error) {
	type boxRead struct {
		ps  []Proc
		err error
	}
	boxes := map[string]boxRead{}
	return func(host string) ([]Proc, error) {
		b, ok := boxes[host]
		if !ok {
			if d.RemoteProcs == nil {
				b.err = errors.New("this run cannot read processes on other machines")
			} else {
				b.ps, b.err = d.RemoteProcs(host)
			}
			boxes[host] = b
		}
		return b.ps, b.err
	}
}

// BoxProcsMark is the line BoxProcs prints between its ps lines and its "<pid> <thread id>" lines.
const BoxProcsMark = "#T3CODE_THREAD_ID"

// BoxProcs is the shell line that lists every process on a box (Linux procps: pid, ppid, etime, CPU time, command), then
// BoxProcsMark, then a line per process for its environment: "<pid> <thread>" when it names a T3 Code thread
// (T3CODE_THREAD_ID: T3 starts each thread's claude with it), "<pid> -" when it cannot be read (another user's, or one
// that ended meanwhile), none when it names no thread. One tr per process: a box runs hundreds.
const BoxProcs = `ps -eww -o pid=,ppid=,etime=,time=,args= || exit; echo '` + BoxProcsMark + `'; nl=$(printf '\nx'); nl=${nl%x}; ` +
	`for f in /proc/[0-9]*/environ; do [ -e "$f" ] || continue; p=${f#/proc/}; p=${p%/environ}; e=$(tr '\0' '\n' 2>/dev/null < "$f") || { echo "$p -"; continue; }; ` +
	`case "$nl$e" in *"${nl}T3CODE_THREAD_ID="*) t=${nl}$e; t=${t#*"${nl}T3CODE_THREAD_ID="}; t=${t%%"$nl"*}; [ -z "$t" ] || echo "$p $t";; esac; done; exit 0`

// boxHold is waitingOn for thread id of who on host, a box: its claudes are the children of a `t3 serve` whose environment
// names the thread (threadClaudes), in the box's own process list (read). With no bus waiter, a Bash task under such a
// claude is its job at work, as a job T3 lists is (th.Background): 12-05, quotes:m1 drew "its job may be gone" 3 times
// while its run went on there. A list or an environment that cannot be read is err, never a hold or a why.
func boxHold(d Deps, read func(string) ([]Proc, error), host, id, who, lastReply string, since time.Time) (h waitHold, why string, err error) {
	ps, err := read(host)
	if err != nil {
		return h, "", fmt.Errorf("could not read %s thread %s: %v", host, id, err)
	}
	pids, err := threadClaudes(ps, id)
	if err != nil {
		return h, "", fmt.Errorf("could not read %s thread %s: %v", host, id, err)
	}
	if len(pids) == 0 {
		return h, "no live claude of it was found on " + host + ", so no bus waiter under it", nil
	}
	if h, why, _ = waitingUnder(d, ps, pids, who, lastReply, since); why == "" || h.waiter != "" {
		return h, why, nil // with its waiter live, waitingUnder weighed its own job already (review P2-1)
	}
	if pid, what, ok := ownJobOf(ps, pids); ok {
		return waitHold{item: fmt.Sprintf("its own background job (pid %d)", pid), by: "a Bash task under its claude on " + host + ": " + what}, "", nil
	}
	return h, why, nil
}

// boxHoldLine says, for the dry run, what the box's own processes say of thread id of who on host whose last reply ends
// on ⏳ (boxHold), whatever its idle time: held and on what, not held and why, or the read that failed (bad).
func boxHoldLine(d Deps, read func(string) ([]Proc, error), host, id, who string, th T3Thread) (line string, bad bool) {
	at := id + " on " + host + ": box hold: "
	h, why, err := boxHold(d, read, host, id, who, th.LastReply, th.Updated)
	waiter := ""
	if h.waiter != "" {
		waiter = ", bus waiter " + h.waiter + " live"
	}
	switch {
	case err != nil:
		return at + err.Error(), true
	case why != "":
		return at + "not held: " + why, false
	case h.purpose != "":
		return fmt.Sprintf("%sheld: IDLE, waiting on purpose: %q%s", at, h.purpose, waiter), false
	case h.item == "":
		return fmt.Sprintf("%sheld: WAITING ON ITS BUS (%s)%s", at, h.onBusText(), waiter), false
	}
	return fmt.Sprintf("%sheld: WAITING ON %s (%s)%s", at, h.item, h.by, waiter), false
}
