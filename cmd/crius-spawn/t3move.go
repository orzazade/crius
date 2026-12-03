package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/quota"
	"github.com/orzazade/crius/internal/sessionstate"
)

// t3Mover is -move of a role that runs as a T3 Code thread: the same thread is switched to the T3 provider instance
// that runs in the picked account's folder. 12-04 live check (t3 v0.1.11): a thread switched claude-work-max ->
// claude-max3 -> claude-work-max kept one Claude session (one transcript, no handoff) and answered from before the
// switches. Both folders write to one projects/ folder, and the pick keeps to folders that write where the thread's
// current folder does (11-18: AXI api-split, switched to instance claude-max2, whose folder ~/.claude-max2-personal is
// another persona's, opened a new session with "Context handoff (full_thread_summary)"; likely that cause, not proven).
// The move never starts a thread, never asks for a fresh context and never interrupts a run:
// a busy thread gets one bus line and is switched only once it is idle.
type t3Mover struct {
	home      string
	cli       func(stdin string, args ...string) (string, error) // runs t3 (runT3)
	instances func() (map[string]string, error)                  // T3's enabled Claude instances: id -> config folder
	post      func(project, role, text string) error             // posts one bus line asking project:role to act
	// switchTo changes the thread's provider instance, keeping its model. The t3 CLI has no command for it (t3 v0.1.11:
	// thread list, start, send, show); T3's MCP tool t3_thread_configure does it. noSwitch stands in until one exists.
	switchTo    func(thread, instance, model string) error
	log         io.Writer           // where the wait says what it waits on
	now         func() time.Time    // the clock the wait's limit is read on
	sleep       func(time.Duration) // the pause between two reads of the thread
	wait, limit time.Duration
}

// t3MoveLimit bounds the wait for a busy thread to go idle: under the 10 min a caller's shell command may run, so its
// refusal is seen (11-21: a longer silent wait outlived Crius's own).
const t3MoveLimit = 8 * time.Minute

// errNoSwitch: nothing here can change a thread's provider instance.
var errNoSwitch = errors.New("the t3 CLI has no command that changes a thread's provider instance (t3 thread has only list, start, send and show)")

// noSwitch is the switch while the t3 CLI has none.
func noSwitch(thread, instance, model string) error { return errNoSwitch }

// move moves the role's thread to the account want names ("" or "max": the rule's pick), on the provider instance that
// runs in that account's folder, one of the persona the thread's current folder belongs to. A thread already on that
// instance, whose role is still filed on another folder, was switched outside crius-spawn: the move is finished (read
// back, filed, told). Every refusal names what held it and says nothing moved.
func (m t3Mover) move(project, role, want string, r sessionstate.State, thread string,
	pick func(project, want, config string) (string, string, error)) (string, error) {
	sh, err := m.show(thread)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w; nothing moved", project, role, err)
	}
	all, err := m.instances()
	if err != nil {
		return "", fmt.Errorf("%s %s: T3 provider instances: %w; nothing moved", project, role, err)
	}
	cur, ok := all[sh.instance]
	if !ok {
		return "", fmt.Errorf("%s %s: T3 thread %s runs on provider instance %q, which T3's settings list as no enabled Claude "+
			"instance, so its account is unknown; nothing moved", project, role, thread, sh.instance)
	}
	as, err := quota.LoadAccounts(m.home)
	if err != nil {
		return "", err
	}
	from := "an account no row lists"
	if a := as.Dir(cur); a != nil {
		from = a.Name
	}
	if want == "" {
		want = "max"
	}
	acct, dir, err := pick(project, want, cur)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w; nothing moved", project, role, err)
	}
	if acct == "" || dir == "" {
		return "", fmt.Errorf("%s %s: no Max account to move to; nothing moved", project, role)
	}
	inst, err := instanceIn(all, acct, dir)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w; nothing moved", project, role, err)
	}
	to := move3{project: project, role: role, id: r.SessionID, thread: thread, from: from, acct: acct, dir: dir,
		was: sh.instance, inst: inst, model: sh.model}
	if sh.instance == inst {
		if samePath(r.FiledConfig()) == samePath(dir) {
			return "", fmt.Errorf("%s %s: already on %s (T3 thread %s on provider instance %s): nothing moved", project, role, acct, thread, inst)
		}
		// switched outside crius-spawn: the role's file still names the folder it left
		to.from, to.was = "an account no row lists", "(switched outside crius-spawn)"
		if a := as.Dir(r.FiledConfig()); a != nil {
			to.from = a.Name
		}
		return m.finish(to)
	}
	if err := m.idle(to); err != nil {
		return "", err
	}
	if err := m.switchTo(thread, inst, sh.model); err != nil {
		if errors.Is(err, errNoSwitch) {
			return "", fmt.Errorf("%s %s: T3 thread %s is idle, but %w; nothing moved. Switch it now with T3's tool: "+
				`t3_thread_configure threadId=%s modelSelection={"instanceId":%q,"model":%q}, then run `+
				"crius-spawn -move -account %s %s %s again: it reads the switch back, files the role on %s and tells it to continue",
				project, role, thread, err, thread, inst, sh.model, acct, project, role, dir)
		}
		return "", fmt.Errorf("%s %s: switching T3 thread %s to provider instance %s failed: %w; look at `t3 thread show %s` before "+
			"trying again, as it may have switched", project, role, thread, inst, err, thread)
	}
	return m.finish(to)
}

// move3 is one move of a role's thread: from account from on instance was, to account acct on instance inst (folder dir).
type move3 struct {
	project, role, id, thread string
	from, acct, dir           string
	was, inst, model          string
}

// finish reads the thread back on the new instance with its model kept, files the role on the new folder, then tells
// the role it moved. A read-back that does not match fails loudly, and the role is neither filed nor told.
func (m t3Mover) finish(t move3) (string, error) {
	sh, err := m.show(t.thread)
	if err != nil {
		return "", fmt.Errorf("%s %s: T3 thread %s was switched to %s, but cannot be read back: %w; the role is not filed on %s "+
			"nor told; run -move again once `t3 thread show %s` answers", t.project, t.role, t.thread, t.inst, err, t.dir, t.thread)
	}
	if sh.instance != t.inst {
		return "", fmt.Errorf("%s %s: T3 thread %s runs on provider instance %q after the switch, not %q: not moved; the role is "+
			"neither filed on %s nor told", t.project, t.role, t.thread, sh.instance, t.inst, t.dir)
	}
	if t.model != "" && sh.model != t.model {
		return "", fmt.Errorf("%s %s: T3 thread %s is on %s now, but runs model %q, not %q: the role is neither filed on %s nor told",
			t.project, t.role, t.thread, t.inst, sh.model, t.model, t.dir)
	}
	if err := (mover{home: m.home}).file(t.project, t.role, t.id, "", t.dir); err != nil {
		return "", fmt.Errorf("%s %s: T3 thread %s runs on %s now, but %w; the role is not told", t.project, t.role, t.thread, t.inst, err)
	}
	msg := fmt.Sprintf("moved to %s, same thread; continue", t.acct)
	if _, err := m.cli(msg, "thread", "send", "--json", t.thread, "-"); err != nil {
		return "", fmt.Errorf("%s %s: T3 thread %s runs on %s and is filed on %s, but telling it failed: t3 thread send: %v; send it %q",
			t.project, t.role, t.thread, t.inst, t.dir, err, msg)
	}
	return fmt.Sprintf("OK %s %s T3 thread %s moved %s -> %s: provider instance %s -> %s, model %s, filed on %s; told it %q",
		t.project, t.role, t.thread, t.from, t.acct, t.was, t.inst, sh.model, t.dir, msg), nil
}

// idle waits, up to m.limit, until the thread is idle: threadBusy names nothing and T3 lists no background job (T3
// refuses a switch while background agents or commands run). On the first busy read it posts one bus line asking the
// role to end its turn with nothing running. It says on m.log what it waits on when that changes and once a minute.
func (m t3Mover) idle(t move3) error {
	start := m.now()
	var why string
	var said time.Time
	asked := false
	for {
		sh, err := m.show(t.thread)
		if err != nil {
			return fmt.Errorf("%s %s: %w; nothing moved (still on %s)", t.project, t.role, err, t.from)
		}
		busy := threadBusy(sh.th)
		if len(sh.jobs) > 0 {
			var listed []string
			for _, j := range sh.jobs {
				listed = append(listed, j.String())
			}
			busy = append(busy, "background job(s) "+strings.Join(listed, ", "))
		}
		if len(busy) == 0 {
			return nil
		}
		hold := strings.Join(busy, "; ")
		if !asked {
			asked = true
			text := fmt.Sprintf("crius-spawn -move switches this same thread to %s once it is idle: end your turn with nothing "+
				"running (no background job, no open question). Busy now: %s", t.acct, hold)
			if err := m.post(t.project, t.role, text); err != nil {
				fmt.Fprintf(m.log, "crius-spawn: the bus line to %s:%s was not posted (%v); still waiting\n", t.project, t.role, err)
			}
		}
		now := m.now()
		if hold != why || now.Sub(said) >= time.Minute {
			why, said = hold, now
			fmt.Fprintf(m.log, "crius-spawn: waiting on T3 thread %s (%s of %s): %s\n", t.thread, now.Sub(start).Round(time.Second), m.limit, why)
		}
		if !now.Before(start.Add(m.limit)) {
			return fmt.Errorf("%s %s: T3 thread %s is still busy after %s (limit %s): %s; nothing moved (still on %s). Next: run "+
				"-move again once the role has ended its turn with nothing running", t.project, t.role, t.thread,
				now.Sub(start).Round(time.Second), m.limit, why, t.from)
		}
		m.sleep(m.wait)
	}
}

// show reads the thread with `t3 thread show --json`.
func (m t3Mover) show(thread string) (shown, error) {
	out, err := m.cli("", "thread", "show", "--json", "--messages", "10", thread)
	if err != nil {
		return shown{}, fmt.Errorf("cannot read T3 thread %s: %v", thread, err)
	}
	return parseShow([]byte(out))
}

// instanceIn is the one enabled T3 Claude instance that runs in dir, account acct's folder; none, or more than one, is
// an error that names them: no guess.
func instanceIn(all map[string]string, acct, dir string) (string, error) {
	var ids []string
	for id, home := range all {
		if samePath(home) == samePath(dir) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	switch len(ids) {
	case 1:
		return ids[0], nil
	case 0:
		return "", fmt.Errorf("no enabled T3 Claude provider instance runs in %s (account %s): add one in T3 Code's settings", dir, acct)
	}
	return "", fmt.Errorf("T3 provider instances %s all run in %s (account %s): turn all but one off in T3 Code's settings",
		strings.Join(ids, ", "), dir, acct)
}

// samePath is a folder as the disk names it, so a link and its target are one folder.
func samePath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// hexWord is a word bus-post would take for a commit id (as crius-overlap marks them).
var hexWord = regexp.MustCompile(`^[0-9A-Fa-f]{7,40}$`)

// postAsk posts an ASK from crius:lead to project:role on the project's bus log, <home>/bus/<project>.log, with
// <home>/bin/bus-post, which also hands it to the role's T3 thread as its next turn. The text's hex words (job and thread
// ids) are marked as no commit. bus-post's exit 5 is posted (no live session named); 8 is posted but not handed to the
// thread, an error, as the role may never see it.
func postAsk(home, project, role, text string) error {
	var notSha []string
	for _, w := range strings.FieldsFunc(text, func(r rune) bool {
		return !(r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) {
		if hexWord.MatchString(w) {
			notSha = append(notSha, w)
		}
	}
	cmd := exec.Command(filepath.Join(home, "bin", "bus-post"), filepath.Join(home, "bus", project+".log"), "ASK", "crius:lead",
		project+":"+role, text)
	cmd.Env = append(os.Environ(), "SAY_NOT_SHA="+strings.Join(notSha, ","))
	got, err := cmd.CombinedOutput()
	said := strings.Join(strings.Fields(string(got)), " ")
	var ee *exec.ExitError
	switch {
	case err == nil, errors.As(err, &ee) && ee.ExitCode() == rcNoSession:
		return nil
	case errors.As(err, &ee) && ee.ExitCode() == rcNotDelivered:
		return fmt.Errorf("posted, but not handed to its T3 thread: %s", said)
	}
	return fmt.Errorf("bus-post: %v: %s", err, said)
}

// bus-post's exits that still posted the line (cmd/bus-post guards.go).
const (
	rcNoSession    = 5 // no live session is named
	rcNotDelivered = 8 // a T3 thread it names did not get it
)
