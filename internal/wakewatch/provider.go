package wakewatch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The provider-error sweep restarts a session whose last turn died on a provider error (night 11-16: Crius ran it as a
// model turn every 5 min since 11-13, 288 a day, nearly all finding nothing). It looks at every T3 Code thread whose
// latest run failed or was interrupted, and at each remote tmux tab running Claude Code (found on the boxes themselves:
// ProviderDeps.Boxes, and any extra in ProviderTabsFile), and types a fixed carry-on line once per stop. A second
// stop of the same session within providerAgain of a restart is said to Crius instead, so it
// never loops. Each restart is one bus line and wakes Crius; what it cannot look at is said to Crius, never "none".
//
// The same look at each remote tab times an open dialog there, as the stuck-prompt check (stuckprompt.go) does for the
// Mac's own sessions: one open promptAfter wakes Crius once (11-17: Legion quotes:qa sat on a `git clean -f` permission
// prompt 05:30-12:41 and nobody was woken, as that check reads only the Mac's hook log). A tab that cannot be read keeps
// its prompt's timer; it is a failed look (said after lookMisses in a row: looks.go), never "no prompt". The same look
// finds a tab that stopped taking input (frozen.go).
//
// Until 12-02 only the tabs in ProviderTabsFile were read: AXI moved to ThinkPad axi:lead, nobody added it, and it sat
// on a permission prompt 23 h and then 9 h 20 min unseen.
//
// It also times a remote tab whose last reply asks Crius or the owner (RemoteAsk), as wakewatch's 10-min ask rule does
// for the Mac's cmux tabs: one ask open promptAfter wakes Crius once, unless the role posted a NEED, NEED-<X> or ASK line
// on its bus in that turn (11-19 18:49: the Staffy builder on the ThinkPad asked in its tab only and sat idle 80 min
// before Crius saw it by chance). A reply that ends on ⏳ or ✅ never counts.

const (
	providerAgain = 15 * time.Minute // a stop this soon after a restart is said to Crius, not restarted again
	providerLoud  = time.Hour        // a "could not look" is said to Crius when it starts, then once an hour while it lasts
	providerKeep  = 7 * 24 * time.Hour
	providerOld   = 12 * time.Hour // a thread stopped longer ago was left so on purpose (Crius swept every 5 min since 11-13)
)

// ThreadText is what a T3 thread stopped by a provider error is sent; %s is the error.
const ThreadText = "Crius: your last turn failed on a provider error (%s), not your work. Carry on where you were; re-arm your bus waiter first."

// TabText is what a remote tab stopped by a provider error is sent.
const TabText = "continue: your last turn hit a provider error; carry on and re-arm your waiter"

// FailedThread is a T3 Code thread whose latest run failed or was interrupted, with the newest error item of that run
// (Class and Message are "" when the run has none). Env is the machine whose T3 holds it: "" the Mac, else a box of
// Remotes ("legion").
type FailedThread struct {
	ID, Title, Project, Run, Status string
	Ended                           time.Time
	Class, Message                  string
	Env                             string
}

// RemoteTab is a tmux window running Claude Code on another machine: a box named in the playbook's hosts.json
// (legion, thinkpad) and its session:window.
type RemoteTab struct{ Box, Target string }

func (t RemoteTab) String() string { return t.Box + " " + t.Target }

// BoxTabs is one look at a box's tmux windows: the tabs running Claude, the Claude windows that cannot be looked at
// (session:window -> why), and why the box could not be listed at all. No tmux server there is no tabs, not an Err.
type BoxTabs struct {
	Box  string
	Tabs []RemoteTab
	Odd  map[string]error
	Err  error
}

// ProviderDeps is what the sweep reads and does. Boxes lists the tmux windows of every box; Tabs gives the extras in
// ProviderTabsFile, looked at whatever runs there. Capture gives a tab's screen with dim text (Claude Code's grey
// suggestion in an empty box) taken out. Post puts one line of type typ on Crius's bus. With Dry it sends, posts and
// saves nothing and only says what it would do. Procs, Claude and SSH are read only to tell Crius how to restart a frozen
// tab: Procs as in RestartDeps; Claude gives a claude's session file on its box (its path, then its JSON on one line)
// and its raw command line from /proc on the next (NUL as \x01, newline as \x02; empty without /proc); SSH gives the
// command that runs a shell line on the tab's box. Session gives the Claude Code session running in a tab, as ReadSession
// reads it ("" when there is none to read).
type ProviderDeps struct {
	Home       string
	Now        time.Time
	Threads    func() ([]FailedThread, error)
	Boxes      func() ([]BoxTabs, error)
	Tabs       func() ([]RemoteTab, error)
	Capture    func(RemoteTab) (string, error)
	Procs      func(RemoteTab) (string, error)
	Claude     func(t RemoteTab, pid int) (string, error)
	SSH        func(RemoteTab) ([]string, error)
	Session    func(RemoteTab) (string, error)
	SendThread func(id, text string) error
	SendTab    func(t RemoteTab, text string) error
	Post       func(typ, text string) error
	SendCrius  func(text string) error
	Dry        bool
}

// ProviderReport says what one sweep saw and did, one line per action.
type ProviderReport struct {
	Threads, Tabs, Stopped int
	Prompts                int // remote tabs read with a dialog open
	Asks                   int // remote tabs read whose last reply asks Crius or the owner
	Unsent                 int // remote tabs read with unsent text in the box and no turn running
	Actions                []string
}

type providerStop struct {
	At  time.Time
	Did string
}

type providerState struct {
	LastRun   time.Time
	Stops     map[string]providerStop // a stop seen: "t3 <thread> <run>" or "tab <box> <target> <hash>"
	Restarted map[string]time.Time    // a session's last restart: "t3 <thread>" or "tab <box> <target>"
	Failing   map[string]time.Time    // a "could not look" said to Crius, by what could not be looked at
	Missed    map[string]int          // what could not be looked at -> sweeps in a row it failed
	Prompts   map[string]remotePrompt // "<box> <target>" -> the dialog open in that tab
	Asks      map[string]remotePrompt // "<box> <target>" -> what that tab's last reply asks (RemoteAsk)
	Frozen    map[string]frozenLook   // "<box> <target>" -> its box holding unsent text
}

// remotePrompt is a remote tab's open dialog: its hash (promptKey, so a rewrap keeps it), when first seen, and whether
// Crius was told.
type remotePrompt struct {
	Hash  string
	Since time.Time
	Said  bool
}

// ProviderStateFile is where the sweep keeps what it did.
func ProviderStateFile(home string) string {
	return filepath.Join(home, "state", "provider-errors.json")
}

// ProviderTabsFile lists extra remote tabs, one "<box> <session:window>" per line ("#" starts a comment). The sweep finds
// every window running claude by itself; a line here adds one it would not find (claude under another command's name)
// and makes a listed tab that is gone a failed look.
func ProviderTabsFile(home string) string { return filepath.Join(home, "provider-tabs.txt") }

var (
	// providerRe: Claude Code's or T3's API failure line (403 Cloudflare 11-13, a 5xx, overloaded, the network), not the
	// session's own words: a bare "503" in a reply is not one.
	providerRe = regexp.MustCompile(`(?i)API Error|Cloudflare|overloaded_error`)
	// notCuredRe: what "carry on" does not cure. A usage limit waits for its reset (the quota checks); a 401 or a
	// sign-in the owner must renew waits for him (the 403 Cloudflare line says "Please run /login" too, and is cured).
	notCuredRe = regexp.MustCompile(`(?i)rate limit|usage limit|\b429\b|\b401\b|authentication_error|could not authenticate|invalid api key|OAuth token`)
)

// providerError says whether an error text is a provider error worth one carry-on.
func providerError(text string) bool {
	return providerRe.MatchString(text) && !notCuredRe.MatchString(text) && !strings.Contains(text, "Retrying in")
}

// ProviderStop gives the error line a tab's last turn died on, when the tab sits at an idle, empty input box after a
// provider error: no working line, no dialog, nothing typed in the box, and no ❓ ✅ ⏳ after the error (a later reply
// that only mentions it). key names the stop: the error line and the "✻ … done <time>" line under it, so the same stop
// read again keeps its key while the shell count beside it changes. With no "✻" line, the text above the error stands
// in for it: a stop after a restart then differs from the one before (the restart's text is above it).
func ProviderStop(text string) (line, key string, ok bool) {
	body, _, boxed := split(text)
	if !boxed || spinning(text) || strings.Contains(text, "esc to interrupt") || LivePrompt(text) {
		return "", "", false
	}
	if typed, _ := Prompt(text); strings.TrimSpace(typed) != "" {
		return "", "", false
	}
	lines := dropIdleCompaction(strings.Split(body, "\n")) // an idle compaction under the stop leaves it a stop
	for i := len(lines) - 1; i >= 0; i-- {
		m := replyRe.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		t := strings.TrimSpace(m[1])
		if !providerError(t) || strings.ContainsAny(strings.Join(lines[i:], "\n"), "❓✅⏳") {
			return "", "", false
		}
		k := ""
		for _, l := range lines[i+1:] {
			if l = strings.TrimSpace(l); strings.HasPrefix(l, "✻") {
				parts := strings.SplitN(l, " · ", 3)
				k = strings.Join(parts[:min(2, len(parts))], " · ")
				break
			}
		}
		if k == "" { // no "✻ … done" line: the last 200 characters above the error, white space taken out, so a
			// resize that rewraps them keeps the key
			var above []string
			for j := i - 1; j >= 0; j-- {
				if l := strings.TrimSpace(lines[j]); !strings.HasPrefix(l, "✻") {
					above = append([]string{strings.Join(strings.Fields(l), "")}, above...)
				}
			}
			r := []rune(strings.Join(above, ""))
			k = string(r[max(0, len(r)-200):])
		}
		k = strings.Join(strings.Fields(t), "") + "\n" + k
		h := sha256.Sum256([]byte(k))
		return t, hex.EncodeToString(h[:6]), true
	}
	return "", "", false
}

// ProviderErrors runs one sweep. The error names each thing it could not look at, read, send or save; each of those
// is also said to Crius (a "could not look" once it failed lookMisses sweeps in a row, then once an hour while it
// lasts). 11-17 12:37: a 2-minute router restart failed one sweep's ssh to four tabs and woke Crius four times; the next
// sweep looked fine (looks.go).
func ProviderErrors(d ProviderDeps) (ProviderReport, error) {
	var rep ProviderReport
	var errs []error
	st, loadErr := loadProvider(d.Home)
	say := func(typ, text string) {
		rep.Actions = append(rep.Actions, typ+": "+text)
		if d.Dry {
			return
		}
		if err := d.Post(typ, text); err != nil {
			errs = append(errs, fmt.Errorf("bus: %v", err))
		}
		if err := d.SendCrius(text); err != nil {
			errs = append(errs, fmt.Errorf("telling Crius: %v", err))
		}
	}
	if loadErr != nil { // set aside, so one bad file does not stop every later sweep; what it held may be done again
		aside := ProviderStateFile(d.Home) + ".bad"
		if !d.Dry {
			if err := os.Rename(ProviderStateFile(d.Home), aside); err != nil {
				errs = append(errs, err)
			}
		}
		errs = append(errs, loadErr)
		say("ALERT", fmt.Sprintf("the provider-error sweep could not read its state (%v); set aside as %s and started afresh", loadErr, aside))
	}
	prev := st.LastRun // a tab stop seen now happened after the last look
	looked := map[string]bool{}
	missed := newMisses(st.Missed) // what looked fine this sweep starts its count again
	cannot := func(what string, err error) {
		errs = append(errs, fmt.Errorf("could not look at %s: %v", what, err))
		looked[what] = true
		if _, due := missed.fail(what); !due {
			return
		}
		if last, ok := st.Failing[what]; ok && d.Now.Sub(last) < providerLoud {
			return
		}
		st.Failing[what] = d.Now
		say("ALERT", fmt.Sprintf("the provider-error sweep could not look at %s, so a session stopped there, waiting on a prompt or asking a question is not seen: %v", what, err))
	}
	// stop handles one session stopped by a provider error: restart it once, or tell Crius when it stopped again soon
	// after a restart, or when the restart could not be sent.
	stop := func(session, key, who, errText string, at time.Time, send func() error) {
		rep.Stopped++
		if _, seen := st.Stops[key]; seen {
			return
		}
		if last, ok := st.Restarted[session]; ok && !at.Before(last) && at.Sub(last) <= providerAgain {
			st.Stops[key] = providerStop{d.Now, "alerted"}
			say("ALERT", fmt.Sprintf("%s stopped again on a provider error (%s) %d min after the watchdog restarted it; not restarted again: look at it",
				who, errText, int(at.Sub(last).Minutes())))
			return
		}
		if d.Dry {
			rep.Actions = append(rep.Actions, fmt.Sprintf("would restart %s after a provider error (%s)", who, errText))
			return
		}
		// saved before the send: a restart that cannot be recorded is not sent, or every run would send it again
		lastRestart, restartedBefore := st.Restarted[session]
		st.Stops[key] = providerStop{d.Now, "restarted"}
		st.Restarted[session] = d.Now
		if err := saveProvider(d.Home, st); err != nil {
			delete(st.Stops, key)
			if restartedBefore {
				st.Restarted[session] = lastRestart
			} else {
				delete(st.Restarted, session)
			}
			errs = append(errs, fmt.Errorf("not restarting %s: its state could not be saved: %v", who, err))
			say("ALERT", fmt.Sprintf("%s stopped on a provider error (%s); not restarted, as the watchdog cannot save its state: %v. Look at it", who, errText, err))
			return
		}
		if err := send(); err != nil {
			st.Stops[key] = providerStop{d.Now, "send failed"}
			errs = append(errs, fmt.Errorf("restarting %s: %v", who, err))
			say("ALERT", fmt.Sprintf("%s stopped on a provider error (%s) and the watchdog could not restart it: %v. Look at it", who, errText, err))
			return
		}
		say("INFO", fmt.Sprintf("watchdog restarted %s after a provider error (%s)", who, errText))
	}

	threads, err := d.Threads()
	if err != nil { // each store that could not be read is its own failed look: one box down hides no other
		errs := []error{err}
		if j, ok := err.(interface{ Unwrap() []error }); ok {
			errs = j.Unwrap()
		}
		for _, e := range errs {
			var ee EnvError
			switch {
			case errors.As(e, &ee) && ee.Env != "":
				cannot("the T3 Code threads on "+ee.Env, ee.Err)
			case errors.As(e, &ee):
				cannot("the T3 Code threads", ee.Err)
			default:
				cannot("the T3 Code threads", e)
			}
		}
	}
	rep.Threads = len(threads)
	for _, th := range threads {
		text := th.Message
		at := th.Ended
		if at.IsZero() {
			at = d.Now
		}
		cured := th.Class != "usage_limit" && providerError(text)
		if !cured || th.Env != "" { // no carry-on cures it, or the Mac's t3 cannot send one there
			if th.Status == "failed" || cured {
				if text := deadRun(d, &st, &rep, th, at); text != "" {
					say("ALERT", text)
				}
			}
			continue
		}
		short := []rune(strings.Join(strings.Fields(text), " "))
		text = string(short[:min(len(short), 120)])
		who := fmt.Sprintf("T3 thread %q (%s, %s)", th.Title, th.Project, th.ID)
		if old := d.Now.Sub(at); old > providerOld { // said once, not restarted: it may have been left so on purpose
			key := "t3 " + th.ID + " " + th.Run
			if _, seen := st.Stops[key]; !seen {
				rep.Stopped++
				st.Stops[key] = providerStop{d.Now, "alerted"}
				say("ALERT", fmt.Sprintf("%s stopped on a provider error (%s) %d h ago; not restarted, being that old: look at it", who, text, int(old.Hours())))
			}
			continue
		}
		stop("t3 "+th.ID, "t3 "+th.ID+" "+th.Run, who, text, at, func() error {
			return d.SendThread(th.ID, fmt.Sprintf(ThreadText, text))
		})
	}
	prompts := map[string]remotePrompt{} // replaces st.Prompts: a tab read with no dialog open drops its entry
	asks := map[string]remotePrompt{}    // replaces st.Asks the same way
	frozen := map[string]frozenLook{}    // replaces st.Frozen the same way: a tab read with nothing unsent drops its entry
	var tabs []RemoteTab
	unlisted := map[string]bool{} // boxes whose windows could not be listed
	odd := map[string]bool{}      // tabs running Claude that could not be looked at
	boxes, boxErr := d.Boxes()
	if boxErr != nil {
		cannot("the list of remote boxes", boxErr)
	}
	for _, b := range boxes {
		tabs = append(tabs, b.Tabs...)
		if b.Err != nil {
			cannot("the tmux windows of "+b.Box, b.Err)
			unlisted[b.Box] = true
		}
		for _, what := range slices.Sorted(maps.Keys(b.Odd)) {
			cannot("tab "+b.Box+" "+what, b.Odd[what])
			odd[b.Box+" "+what] = true
		}
	}
	extra, extraErr := d.Tabs()
	if extraErr != nil {
		cannot("the remote tab list "+ProviderTabsFile(d.Home), extraErr)
	}
	tabs = append(tabs, extra...)
	tried := map[string]bool{}
	for _, t := range tabs {
		if tried[t.String()] { // found on its box and listed too
			continue
		}
		tried[t.String()] = true
		screen, err := d.Capture(t)
		if err != nil {
			cannot("tab "+t.String(), err)
			if p, ok := st.Prompts[t.String()]; ok { // not seen is not answered: the timer goes on
				prompts[t.String()] = p
			}
			if a, ok := st.Asks[t.String()]; ok {
				asks[t.String()] = a
			}
			if f, ok := st.Frozen[t.String()]; ok {
				frozen[t.String()] = f
			}
			continue
		}
		rep.Tabs++
		if prompt, open := openDialog(screen); open {
			rep.Prompts++
			p := st.Prompts[t.String()]
			if h := hash(promptKey(prompt)); p.Hash != h {
				p = remotePrompt{Hash: h, Since: d.Now}
			}
			age := d.Now.Sub(p.Since)
			kind := "permission prompt"
			if !strings.Contains(prompt, "Do you want") {
				kind = "question"
			}
			if age >= promptAfter && !p.Said {
				say("ALERT", fmt.Sprintf("%s unanswered for %d min in tab %s: first seen at %s, %q; the tab's screen still shows the dialog",
					kind, int(age.Minutes()), t.String(), p.Since.Format("15:04"), command(screen, prompt)))
				p.Said = true
			} else if d.Dry {
				heard := fmt.Sprintf("Crius hears at %d min", int(promptAfter.Minutes()))
				if p.Said {
					heard = "Crius was told"
				}
				rep.Actions = append(rep.Actions, fmt.Sprintf("%s open %d min in tab %s (%s): %s",
					kind, int(age.Minutes()), t.String(), heard, command(screen, prompt)))
			}
			prompts[t.String()] = p
			continue // a tab on a dialog is never restarted: the dialog waits on an answer, not a carry-on
		}
		if typed, key, ok := Unsent(screen); ok {
			rep.Unsent++
			f := st.Frozen[t.String()]
			if f.Key != key {
				f = frozenLook{Key: key, Since: d.Now}
			}
			if age := d.Now.Sub(f.Since); age >= frozenAfter && !f.Said {
				say("ALERT", frozenAlert(d, t, screen, typed, f))
				f.Said = true
			} else if d.Dry {
				heard := fmt.Sprintf("Crius hears once it lasts %d min", int(frozenAfter.Minutes()))
				if f.Said {
					heard = "Crius was told"
				}
				rep.Actions = append(rep.Actions, fmt.Sprintf("unsent text in the box of tab %s for %d min, no turn running (%s): %q",
					t, int(age.Minutes()), heard, typed))
			}
			frozen[t.String()] = f
			continue // a box holding text is no provider stop (ProviderStop wants it empty)
		}
		if d.Session != nil {
			answer, err := d.Session(t)
			var look SessionLook
			if err == nil {
				look, err = ReadSession(answer)
			}
			if err != nil {
				cannot("the session of tab "+t.String(), err)
			} else if look.Stopped && d.Now.Sub(look.At) >= boxStallAfter {
				rep.Stopped++
				k := "session " + t.String() + " " + look.Session + " " + look.At.UTC().Format(time.RFC3339Nano)
				if _, seen := st.Stops[k]; !seen && toldOfTab(&st, t, look.At) {
					st.Stops[k] = providerStop{d.Now, "alerted"} // the screen check already said this stop to Crius
				} else if !seen {
					st.Stops[k] = providerStop{d.Now, "alerted"}
					say("ALERT", fmt.Sprintf("tab %s (Claude Code session %s) died on %q at %s and has sat idle %d min since; not restarted: look at it",
						t, look.Session, look.Line, look.At.Local().Format("2006-01-02 15:04"), int(d.Now.Sub(look.At).Minutes())))
				} else if d.Dry {
					rep.Actions = append(rep.Actions, fmt.Sprintf("tab %s still sits on %q since %s (Crius was told)", t, look.Line, look.At.Local().Format("15:04")))
				}
				continue // a stop this old is said, never restarted blind
			} else if d.Dry {
				said := "no session to read"
				switch {
				case look.Stopped:
					said = fmt.Sprintf("Claude Code session %s died on %q %d min ago (Crius hears at %d min)",
						look.Session, look.Line, int(d.Now.Sub(look.At).Minutes()), int(boxStallAfter.Minutes()))
				case look.Session != "":
					said = fmt.Sprintf("Claude Code session %s read, %s: its last turn did not die on an API Error", look.Session, statusName(look.Status))
				}
				rep.Actions = append(rep.Actions, fmt.Sprintf("tab %s: %s", t, said))
			}
		}
		line, key, ok := ProviderStop(screen)
		if !ok {
			if reply, asking := RemoteAsk(screen); asking {
				rep.Asks++
				a := st.Asks[t.String()]
				ask := askLine(reply)
				if h := hash(askKey(reply, ask)); a.Hash != h {
					a = remotePrompt{Hash: h, Since: d.Now}
				}
				if age := d.Now.Sub(a.Since); age >= promptAfter && !a.Said {
					// a bus line that holds the ask is looked at again each sweep: once Crius answers it there, a tab
					// still on the same ask wakes Crius (a bus line does not wake a tab)
					if text, quiet := askAlert(d.Home, t, screen, ask, a.Since, d.Now); quiet != "" {
						rep.Actions = append(rep.Actions, fmt.Sprintf("tab %s asks, open %d min; no wake: %s", t, int(age.Minutes()), quiet))
					} else {
						say("ALERT", text)
						a.Said = true
					}
				} else if d.Dry {
					heard := fmt.Sprintf("Crius hears at %d min", int(promptAfter.Minutes()))
					if a.Said {
						heard = "Crius was told or the bus has it"
					}
					rep.Actions = append(rep.Actions, fmt.Sprintf("tab %s asks, open %d min (%s): %q", t, int(age.Minutes()), heard, ask))
				}
				asks[t.String()] = a
			} else if d.Dry {
				rep.Actions = append(rep.Actions, fmt.Sprintf("tab %s: no prompt, no provider stop, no open ask", t))
			}
			continue
		}
		at := d.Now
		if !prev.IsZero() && prev.Before(at) {
			at = prev
		}
		stop("tab "+t.String(), "tab "+t.String()+" "+key, "tab "+t.String(), line, at, func() error {
			return d.SendTab(t, TabText)
		})
	}

	// a tab that could not be looked at, or that a list which could not be read may name: its timers go on
	unseen := func(tab string) bool {
		box, _, _ := strings.Cut(tab, " ")
		return !tried[tab] && (boxErr != nil || extraErr != nil || unlisted[box] || odd[tab])
	}
	keepUnseen(prompts, st.Prompts, unseen)
	keepUnseen(asks, st.Asks, unseen)
	keepUnseen(frozen, st.Frozen, unseen)

	for what := range st.Failing { // looked at fine this time: a new failure is said once it fails twice in a row again
		if !looked[what] {
			delete(st.Failing, what)
		}
	}
	st.Missed = missed.counts()
	st.Prompts = prompts
	st.Asks = asks
	st.Frozen = frozen
	for k, s := range st.Stops {
		if d.Now.Sub(s.At) > providerKeep {
			delete(st.Stops, k)
		}
	}
	for k, at := range st.Restarted {
		if d.Now.Sub(at) > providerKeep {
			delete(st.Restarted, k)
		}
	}
	st.LastRun = d.Now
	if !d.Dry {
		if err := saveProvider(d.Home, st); err != nil {
			errs = append(errs, err)
		}
	}
	return rep, errors.Join(errs...)
}

// keepUnseen copies to next each entry of last whose tab was not looked at.
func keepUnseen[T any](next, last map[string]T, unseen func(tab string) bool) {
	for tab, v := range last {
		if unseen(tab) {
			next[tab] = v
		}
	}
}

// loadProvider reads the state; one it cannot read gives an empty state and the error.
func loadProvider(home string) (st providerState, err error) {
	b, err := os.ReadFile(ProviderStateFile(home))
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	} else if err == nil {
		if jerr := json.Unmarshal(b, &st); jerr != nil {
			st, err = providerState{}, fmt.Errorf("%s: %v", ProviderStateFile(home), jerr)
		}
	}
	if st.Stops == nil {
		st.Stops = map[string]providerStop{}
	}
	if st.Restarted == nil {
		st.Restarted = map[string]time.Time{}
	}
	if st.Failing == nil {
		st.Failing = map[string]time.Time{}
	}
	if st.Prompts == nil {
		st.Prompts = map[string]remotePrompt{}
	}
	if st.Asks == nil {
		st.Asks = map[string]remotePrompt{}
	}
	if st.Frozen == nil {
		st.Frozen = map[string]frozenLook{}
	}
	return st, err
}

// saveProvider writes the state through a temp file and a rename, so a run cut short never leaves half a file.
func saveProvider(home string, st providerState) error {
	path := ProviderStateFile(home)
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "provider-errors.json.")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		os.Remove(tmp.Name())
	}
	return werr
}

// ReadProviderTabs reads ProviderTabsFile: no file is no tabs.
func ReadProviderTabs(home string) ([]RemoteTab, error) {
	b, err := os.ReadFile(ProviderTabsFile(home))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []RemoteTab
	for n, l := range strings.Split(string(b), "\n") {
		l, _, _ = strings.Cut(l, "#")
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 {
			return nil, fmt.Errorf("%s line %d: want \"<box> <session:window>\", got %q", ProviderTabsFile(home), n+1, strings.TrimSpace(l))
		}
		out = append(out, RemoteTab{f[0], f[1]})
	}
	return out, nil
}

// ProviderLastRun gives when the sweep last ran and saved its state (zero when never).
func ProviderLastRun(home string) (time.Time, error) {
	st, err := loadProvider(home)
	return st.LastRun, err
}
