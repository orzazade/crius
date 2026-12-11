// Command crius-wakewatch runs one missed-wake check (internal/wakewatch) and exits 1 when it could not finish or not
// reach Crius's tab. launchd starts it every 5 min. "crius-wakewatch after-boot" checks the helpers in
// ~/.crius/helpers.toml instead and names the dead ones to Crius (wakewatch.AfterBoot); launchd starts it once per login.
// "crius-wakewatch clicks" posts each tab that waits on a prompt only the owner may answer (wakewatch.Clicks) and times
// every open prompt (wakewatch.Prompts: crius:ops at 2 min, Crius at 3 or 10 min); launchd
// starts it every minute. "crius-wakewatch signin" prints each Max account's sign-in end and state (wakewatch.Signins), which
// every 5 min run also watches, with Falcon's poll sources (wakewatch falcon.go); "crius-wakewatch signin --alerts" prints
// what that watch would raise now, sent nowhere. Every 5 min run also restarts a session stopped by a provider error (wakewatch.ProviderErrors)
// and, in the same look at each remote tmux tab, wakes Crius for a prompt open there 10 min;
// "crius-wakewatch provider-errors [-fixtures DIR]" runs that sweep dry and prints what it saw and would do.
// "crius-wakewatch t3-remote" runs the check of the T3 threads on other machines dry and prints what it read and would say.
// "crius-wakewatch bets [-now YYYY-MM-DDTHH:MM]" runs the bet stall check (wakewatch.BetsDry) dry, as of now or that minute.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/orzazade/crius/internal/outbox"
	"github.com/orzazade/crius/internal/quota"
	"github.com/orzazade/crius/internal/redact"
	"github.com/orzazade/crius/internal/sessionstate"
	"github.com/orzazade/crius/internal/store"
	"github.com/orzazade/crius/internal/wakewatch"
	"github.com/orzazade/crius/internal/watchdog"
)

var swapRe = regexp.MustCompile(`used = ([\d.]+)([MG])`)

func main() {
	os.Setenv("PATH", toolPath())
	if len(os.Args) == 2 && os.Args[1] == "after-boot" {
		err := wakewatch.AfterBoot(wakewatch.BootDeps{Home: store.Home(), Now: time.Now(), Process: process,
			Launchd: launchd, Send: send})
		if err != nil {
			fmt.Fprintln(os.Stderr, time.Now().Format(time.RFC3339), "crius-wakewatch after-boot:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "clicks" {
		// one read of every tab serves both watches: the owner clicks and the prompt watch (wakewatch.Prompts)
		home, now := store.Home(), time.Now()
		tabs, terr := readScreens(clickLines)
		read := func() ([]wakewatch.Screen, error) { return tabs, terr }
		err := errors.Join(wakewatch.Clicks(wakewatch.ClickDeps{Home: home, Now: now, Screens: read}),
			wakewatch.Prompts(wakewatch.PromptDeps{Home: home, Now: now, Screens: read, SendCrius: send,
				SendTab: func(title, text string) error { return outbox.Send(home, title, text) }, HandedOver: handedOver, Live: live, Push: push,
				CriusHeld: func() (time.Time, string, error) { return outbox.Held(home, wakewatch.CriusTitle) }}))
		if err != nil {
			fmt.Fprintln(os.Stderr, time.Now().Format(time.RFC3339), "crius-wakewatch clicks:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "cmux-closed" {
		// wait-sweep.sh found cmux closed: tell Crius once per close when a role lives in cmux, else nothing (wakewatch.CmuxGone).
		// cmux may have opened since the sweep's read: one that answers a ping now is not closed (review of 5f2527c, P2-7)
		switch ping := ask(map[string][]string{"cmux": toolChecks["cmux"]})["cmux"]; {
		case ping == nil:
			return
		case !wakewatch.CmuxClosed(ping): // neither open nor closed: the sweep says its own line
			fmt.Fprintln(os.Stderr, "crius-wakewatch cmux-closed: cmux is neither open nor closed now:", ping)
			os.Exit(1)
		}
		if err := wakewatch.CmuxGone(store.Home(), time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, "crius-wakewatch cmux-closed:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "flagged" {
		// team-wait.sh asks before it wakes Crius for a sweep line of a tab: exit 0 when OWNER-CLICK posted its live prompt
		if !wakewatch.ClickFlagged(store.Home(), time.Now(), os.Args[2], func() (string, error) { return reread(os.Args[2]) }) {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "gone" {
		// team-wait.sh asks right before it hands Crius a wait line of a tab: exit 0 when the tab shows no prompt now, 1 when
		// it still does, 2 when it cannot be read (the line goes to Crius)
		gone, err := wakewatch.Gone(func() (string, error) { return reread(os.Args[2]) })
		if err != nil {
			fmt.Fprintln(os.Stderr, "crius-wakewatch gone:", err)
			os.Exit(2)
		}
		if !gone {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "signin" && os.Args[2] == "--alerts" {
		// dry run: the sign-in and week alerts one run would raise now, sent nowhere (wakewatch.SigninAlerts)
		a := wakewatch.SigninAlerts(wakewatch.Deps{Home: store.Home(), Now: time.Now(), Signin: signinStatus, Login: loginOf, Spool: spool, Falcon: falconSources})
		for _, l := range a {
			fmt.Println(l)
		}
		fmt.Printf("%d alert(s); nothing sent\n", len(a))
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "signin" {
		// the sign-in watch on its own: each Max account, its end and state, and its login's week, read now (wakewatch.Signins)
		fmt.Print(wakewatch.SigninTable(wakewatch.Signins(wakewatch.SigninReads{Status: signinStatus, Login: loginOf, Spool: spool},
			store.Home(), time.Now()), time.Local))
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "provider-errors" {
		os.Exit(providerCmd(os.Args[2:], os.Stdout)) // the provider-error sweep on its own (wakewatch.ProviderErrors)
	}
	if len(os.Args) >= 3 && os.Args[1] == "restart" {
		// the one safe fresh restart of a role (wakewatch.Restart): refuses while a turn runs, says ready only once no claude
		// of the role runs; on a remote tmux tab, with a brief, it types /clear and then the brief
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintln(os.Stderr, "crius-wakewatch restart:", err)
			os.Exit(wakewatch.RestartFailed)
		}
		d := wakewatch.RestartDeps{Home: store.Home(), Out: os.Stdout,
			Sessions: func() ([]wakewatch.Session, error) { return wakewatch.LiveSessions(home) },
			States: func() ([]sessionstate.State, error) {
				return sessionstate.List(filepath.Join(store.Home(), "sessions"))
			},
			Thread: thread, Tabs: func() ([]wakewatch.RemoteTab, error) { return wakewatch.ReadProviderTabs(store.Home()) },
			Capture: captureTab, Procs: tabProcs, SendTab: sendTab}
		// --from-ready builds the brief from the role's newest READY-RESTART bus line and its template (wakewatch.RestartFromReady)
		// either flag anywhere means that form, so "--dry-run" is never sent as a brief
		if rest := os.Args[3:]; slices.Contains(rest, "--from-ready") || slices.Contains(rest, "--dry-run") {
			dry, ok := fromReadyArgs(rest)
			if !ok {
				fmt.Fprintln(os.Stderr, "usage: crius-wakewatch restart <project:role> --from-ready [--dry-run]")
				os.Exit(2)
			}
			os.Exit(wakewatch.RestartFromReady(wakewatch.FromReadyDeps{RestartDeps: d, Now: time.Now(),
				Read: briefRead, Save: briefSave}, os.Args[2], dry))
		}
		os.Exit(wakewatch.Restart(d, os.Args[2], strings.Join(os.Args[3:], " ")))
	}
	if len(os.Args) >= 2 && os.Args[1] == "waiting" {
		// read only: each role on ⏳ in a T3 thread, WAITING ON the item it waits on, or why its idle alert is not held
		os.Exit(wakewatch.Waiting(wakewatch.Deps{Home: store.Home(), Now: time.Now(), Sessions: func() ([]wakewatch.Session, error) {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, err
			}
			return wakewatch.LiveSessions(home)
		}, States: func() ([]sessionstate.State, error) {
			return sessionstate.List(filepath.Join(store.Home(), "sessions"))
		}, Procs: procs, Thread: thread}, os.Stdout, os.Args[2:]))
	}
	if len(os.Args) == 2 && os.Args[1] == "t3-remote" {
		// the T3 thread check of the threads on other machines (wakewatch.RemoteThreadsFile), dry: what it read and would say
		lines, failed := wakewatch.T3RemoteDry(wakewatch.Deps{Home: store.Home(), Now: time.Now(), RemoteThread: remoteThread, RemoteProcs: remoteProcs})
		fmt.Println(strings.Join(lines, "\n"))
		if failed {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "bets" {
		os.Exit(betsCmd(os.Args[2:], os.Stdout, os.Stderr)) // the bet stall check, dry (wakewatch.BetsDry)
	}
	if len(os.Args) > 1 {
		fmt.Fprintln(os.Stderr, "usage: crius-wakewatch [after-boot | clicks | cmux-closed | flagged <surface> | gone <surface> | signin | provider-errors [-fixtures DIR] | restart <project:role> [brief… | --from-ready [--dry-run]] | waiting [project:role…] | t3-remote | bets [-now YYYY-MM-DDTHH:MM]]")
		os.Exit(2)
	}
	// Messages held on an earlier run go first, so a new alert never jumps ahead of an older one.
	if err := flushOutbox(store.Home(), time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, time.Now().Format(time.RFC3339), "crius-wakewatch: outbox:", err)
	}
	err := wakewatch.Run(wakewatch.Deps{Home: store.Home(), Now: time.Now(), Screens: screens, Reread: reread, Send: send, HandedOver: handedOver,
		Workspaces: workspaces, Resources: resources, Load: loadAvg, Tools: tools, Sessions: func() ([]wakewatch.Session, error) {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, err
			}
			return wakewatch.LiveSessions(home)
		}, States: func() ([]sessionstate.State, error) {
			return sessionstate.List(filepath.Join(store.Home(), "sessions"))
		}, Restore: restore, Waiters: waiters, Typed: outbox.Typed, Procs: procs,
		SendTab: func(title, text string) error { return outbox.Send(store.Home(), title, text) }, Boot: bootTime, Claudes: claudes,
		Thread: thread, RemoteThread: remoteThread, RemoteProcs: remoteProcs, Signin: signinStatus, Login: loginOf, Spool: spool, Falcon: falconSources,
		LastCommit: lastCommit, BetRemote: betRemote})
	// the provider-error sweep runs every 5 min with the rest (night 11-16: it was a Crius model turn on a cron)
	if _, perr := wakewatch.ProviderErrors(providerDeps(time.Now())); perr != nil {
		err = errors.Join(err, fmt.Errorf("provider-error sweep: %w", perr))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, time.Now().Format(time.RFC3339), "crius-wakewatch:", err)
		os.Exit(1)
	}
}

// flushOutbox types what earlier runs held. Each message or file the outbox set aside goes to Crius's bus, as nobody
// else hears of it (a crius-say sender has gone); what it still holds is only logged, as every run would post it again.
// One the bus does not take is named in the error, so the log still has it: it has already left the outbox. The error is
// redacted as the bus line is: it can quote the text a message was typed onto.
func flushOutbox(home string, now time.Time) error {
	aside, held := outbox.Flush(home)
	errs := []error{held}
	for _, e := range aside {
		if err := watchdog.Post(home, now, "outbox set aside a message: "+e.Error()); err != nil {
			errs = append(errs, fmt.Errorf("not posted to the bus (%v): outbox set aside a message: %w", err, e))
		}
	}
	if err := errors.Join(errs...); err != nil {
		text, _ := redact.Redact(err.Error())
		return errors.New(text)
	}
	return nil
}

// workspaces lists every workspace of every cmux window with its name and colour, which the JSON tree does not show.
func workspaces() ([]wakewatch.Workspace, error) {
	b, err := outbox.Cmux("--json", "tree", "--all")
	if err != nil {
		return nil, fmt.Errorf("cmux tree: %v: %s", err, strings.TrimSpace(string(b)))
	}
	var tree struct{ Windows []struct{ Ref string } }
	if err := json.Unmarshal(b, &tree); err != nil {
		return nil, fmt.Errorf("cmux --json tree: %v", err)
	}
	var out []wakewatch.Workspace
	for _, w := range tree.Windows {
		b, err := outbox.Cmux("workspace", "list", "--window", w.Ref, "--json")
		if err != nil {
			return nil, fmt.Errorf("cmux workspace list --window %s: %v: %s", w.Ref, err, strings.TrimSpace(string(b)))
		}
		var list struct {
			Workspaces []struct {
				Ref, Title     string
				HasCustomTitle bool   `json:"has_custom_title"`
				CustomColor    string `json:"custom_color"`
			}
		}
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, fmt.Errorf("cmux workspace list --window %s --json: %v", w.Ref, err)
		}
		for _, ws := range list.Workspaces {
			out = append(out, wakewatch.Workspace{Ref: ws.Ref, Title: ws.Title, Named: ws.HasCustomTitle, Color: ws.CustomColor})
		}
	}
	return out, nil
}

// restore gives the config folders cmux would restore a tab's Claude in after a restart (restoreFolders). The surface id
// alone names the tab: the workspace a session started in is stale once its tab moves (review of fae23e6).
func restore(surface string) ([]string, error) {
	b, err := outbox.Cmux("surface", "resume", "show", "--json", "--surface", surface)
	if err != nil {
		out := strings.TrimSpace(string(b))
		// cmux's answer for a surface id it has no tab for (seen 11-10); a bad handle reads invalid_params instead
		if slices.ContainsFunc(strings.Split(out, "\n"), func(l string) bool { return strings.HasPrefix(l, "Error: not_found:") }) {
			return nil, fmt.Errorf("cmux surface resume show --surface %s: %s: %w", surface, out, wakewatch.ErrTabGone)
		}
		return nil, fmt.Errorf("cmux surface resume show --surface %s: %v: %s", surface, err, out)
	}
	return restoreFolders(b)
}

// restoreFolders reads cmux's resume record of a tab: the CLAUDE_CONFIG_DIR of each Claude record it keeps, its resume
// binding and its restore record ("" for one that sets none): cmux does not say which one a restart uses.
func restoreFolders(b []byte) ([]string, error) {
	type claude *struct {
		Kind        string
		Environment map[string]string
	}
	var r struct {
		Binding claude `json:"resume_binding"`
		Record  claude `json:"restore_record"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("cmux surface resume show --json: %v", err)
	}
	var out []string
	for _, c := range []claude{r.Binding, r.Record} {
		if c != nil && c.Kind == "claude" {
			out = append(out, c.Environment["CLAUDE_CONFIG_DIR"])
		}
	}
	return out, nil
}

// procs lists every process with its parent, start and command line.
func procs() ([]wakewatch.Proc, error) {
	now := time.Now()
	out, err := exec.Command("ps", "-axww", "-o", "pid=,ppid=,etime=,time=,command=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps -axww -o pid=,ppid=,etime=,time=,command=: %v", err)
	}
	return parseProcs(string(out), now)
}

// parseProcs reads ps lines of "pid ppid etime time command" (time: the CPU time used), etime counted back from now; a line that does not read is an
// error, never a missing process.
func parseProcs(ps string, now time.Time) ([]wakewatch.Proc, error) {
	var out []wakewatch.Proc
	for _, line := range strings.Split(ps, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		var ppid int
		var err2 error = errors.New("no ppid")
		if len(f) > 1 {
			ppid, err2 = strconv.Atoi(f[1])
		}
		var age time.Duration
		var err3 error = errors.New("no etime")
		if len(f) > 2 {
			age, err3 = etime(f[2])
		}
		var cpu time.Duration
		var err4 error = errors.New("no time")
		if len(f) > 3 {
			cpu, err4 = cpuTime(f[3])
		}
		if err := errors.Join(err1, err2, err3, err4); err != nil {
			return nil, fmt.Errorf("ps line %q: %v", line, err)
		}
		out = append(out, wakewatch.Proc{PID: pid, PPID: ppid, Start: now.Add(-age).Truncate(time.Second), CPU: cpu, Command: strings.Join(f[4:], " ")})
	}
	if len(out) == 0 {
		return nil, errors.New("ps listed no process")
	}
	return out, nil
}

// cpuTimeRe is ps's CPU time: macOS "mmm:ss.cc" (minutes without end), Linux "[dd-]hh:mm:ss".
var cpuTimeRe = regexp.MustCompile(`^(?:(\d{1,5})-)?(?:(\d{1,2}):)?(\d{1,7}):(\d{2})(?:\.(\d{2}))?$`)

// cpuTime reads ps's CPU time.
func cpuTime(s string) (time.Duration, error) {
	m := cpuTimeRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("time %q", s)
	}
	n := [5]time.Duration{}
	for i, v := range m[1:] {
		if v != "" {
			k, _ := strconv.Atoi(v) // digits only (cpuTimeRe)
			n[i] = time.Duration(k)
		}
	}
	return ((n[0]*24+n[1])*60+n[2])*time.Minute + n[3]*time.Second + n[4]*10*time.Millisecond, nil
}

// etimeRe is ps's elapsed time, "[[d-]hh:]mm:ss" (macOS and Linux procps); etime checks the ranges.
var etimeRe = regexp.MustCompile(`^(?:(?:(\d+)-)?(\d{1,2}):)?(\d{1,2}):(\d{2})$`)

// etime reads ps's elapsed time. Fields stay under 24 h, 60 min and 60 s, except the two forms macOS ps prints at its
// strict "e > 60*60" and "e > 60*60*24" edges: "60:00" (exactly an hour) and "24:00:00" (exactly a day).
func etime(s string) (time.Duration, error) {
	m := etimeRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("etime %q", s)
	}
	n := [4]int{}
	for i, v := range m[1:] {
		if v != "" {
			n[i], _ = strconv.Atoi(v) // digits only (etimeRe)
		}
	}
	d, h, mm, ss := n[0], n[1], n[2], n[3]
	hours, days := m[2] != "", m[1] != ""
	ok := ss < 60 && mm < 60 && h < 24 && len(m[1]) <= 5 // days: 5 digits keeps the duration from overflowing
	if !ok && ss == 0 && mm == 60 && !hours {            // macOS "60:00"
		ok = true
	}
	if !ok && ss == 0 && mm == 0 && h == 24 && !days { // macOS "24:00:00"
		ok = true
	}
	if !ok {
		return 0, fmt.Errorf("etime %q: field out of range", s)
	}
	return time.Duration(((d*24+h)*60+mm)*60+ss) * time.Second, nil
}

// waiters gives the bus logs Crius's live waiters cover (waiterLogs), from every process's command line.
func waiters() ([]string, error) {
	out, err := exec.Command("ps", "-axww", "-o", "command=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps -axww -o command=: %v", err)
	}
	return waiterLogs(string(out)), nil
}

// waiterValue: team-wait.sh options that take a value; --slot and --classify take none. Every other word that is not an
// option is a log it waits on.
var waiterValue = map[string]bool{"--mode": true, "--role": true, "--alias": true, "--boss": true, "--quiet": true,
	"--cursor": true, "--from": true, "--max-hours": true, "--digest": true, "--watch-dir": true}

// waiterLogs reads ps lines (one command each) and gives the logs named by each team-wait.sh process run with --mode
// crius, and every *.log now in the folder of its --watch-dir. Only a process that runs the script counts: its first word, or the second after an interpreter (/bin/bash
// team-wait.sh). A shell that runs it with -c shows the same words, quoted, and is not the waiter. A path with a space
// is split as ps prints it, so it matches no bus log and that log stays uncovered (loud, not silent).
func waiterLogs(ps string) []string {
	var out []string
	for _, line := range strings.Split(ps, "\n") {
		w := strings.Fields(line)
		at := slices.IndexFunc(w, func(s string) bool { return filepath.Base(s) == "team-wait.sh" })
		if at < 0 || at > 1 {
			continue
		}
		var mode string
		var logs []string
		for i := at + 1; i < len(w); i++ {
			opt, val, eq := strings.Cut(w[i], "=")
			switch {
			case !strings.HasPrefix(opt, "--"):
				logs = append(logs, w[i])
			case !waiterValue[opt] || eq:
			case i+1 < len(w):
				i++
				val = w[i]
			}
			switch opt {
			case "--mode":
				mode = val
			case "--watch-dir": // it reads every *.log there on each poll
				all, _ := filepath.Glob(filepath.Join(val, "*.log")) // the pattern is fixed: no error
				logs = append(logs, all...)
			}
		}
		if mode == "crius" {
			out = append(out, logs...)
		}
	}
	return out
}

// screens reads the last 30 lines of every terminal tab in cmux. A tab whose read fails comes back with Err set.
func screens() ([]wakewatch.Screen, error) { return readScreens("30") }

// clickLines is how deep the owner-click checks read a tab: a tall dialog keeps its tool, its reason and the PR title in view.
const clickLines = "80"

// reread reads one tab as deep as the owner-click run does.
func reread(surface string) (string, error) {
	text, err := outbox.Cmux("read-screen", "--surface", surface, "--lines", clickLines)
	return string(text), err
}

// readScreens reads the last lines of every terminal tab in cmux.
func readScreens(lines string) ([]wakewatch.Screen, error) {
	tabs, err := outbox.Terminals()
	if err != nil {
		return nil, err
	}
	var out []wakewatch.Screen
	for _, tab := range tabs {
		text, err := outbox.Cmux("read-screen", "--surface", tab.Surface, "--lines", lines)
		if err != nil {
			out = append(out, wakewatch.Screen{Surface: tab.Surface, ID: tab.ID, Title: tab.Title, Err: fmt.Sprintf("cmux read-screen: %v: %s", err, strings.TrimSpace(string(text)))})
			continue
		}
		out = append(out, wakewatch.Screen{Surface: tab.Surface, ID: tab.ID, Title: tab.Title, Text: string(text)})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("cmux tree lists no terminal tab")
	}
	return out, nil
}

// launchd tells whether a launchd job is loaded in the user's session; launchctl print exits 113 for one that is not.
func launchd(label string) (bool, error) {
	out, err := exec.Command("launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), label)).CombinedOutput()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 113 {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("launchctl print %s: %v %s", label, err, strings.TrimSpace(string(out)))
	}
	return true, nil
}

// send stores text for Crius's own tab and types it there (internal/outbox). The tab is the one terminal in cmux
// titled "crius" (a file naming it went stale when Crius handed over to a new tab). Text held by a draft in Crius's
// box stays stored, and the next run types it first.
func send(text string) error { return outbox.Send(store.Home(), wakewatch.CriusTitle, text) }

// live says why the tab has no Claude in front, nil when it has: the check the outbox makes before it types.
func live(surface string) error {
	tabs, err := outbox.Terminals()
	if err != nil {
		return err
	}
	for _, t := range tabs {
		if t.Surface != surface {
			continue
		}
		front, err := outbox.Front(t.TTY)
		if err != nil {
			return err
		}
		if filepath.Base(front) != "claude" {
			return fmt.Errorf("runs %q in front, not Claude", front)
		}
		return nil
	}
	return fmt.Errorf("cmux tree --all lists no terminal %s", surface)
}

// push posts a macOS banner and a cmux notification on the tab, for the owner (the launchd job has no Claude Code
// session to send a mobile push from).
func push(surface, title, body string) error {
	ctx, cancel := context.WithTimeout(context.Background(), toolWait)
	defer cancel()
	args := []string{"notify", "--title", title, "--body", body, "--desktop", "true"}
	if surface != "" { // no tab found: a banner with no tab to point at
		args = append(args, "--surface", surface)
	}
	out, err := exec.CommandContext(ctx, "cmux", args...).CombinedOutput()
	if ctx.Err() != nil {
		return fmt.Errorf("cmux notify: no answer in %v", toolWait)
	}
	if err != nil {
		return fmt.Errorf("cmux notify: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// handedOver: outbox.Send kept the text (typed by a later run) or set it aside after it may have gone.
func handedOver(err error) bool {
	return errors.Is(err, outbox.ErrHeld) || errors.Is(err, outbox.ErrOnto) || errors.Is(err, outbox.ErrMaybeSent)
}

// resources gives the free disk of the volume holding the home folder and the swap in use, both in GB.
func resources() (float64, float64, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return 0, 0, err
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(home, &fs); err != nil {
		return 0, 0, fmt.Errorf("statfs %s: %v", home, err)
	}
	// launchd's PATH has no /usr/sbin.
	out, err := exec.Command("/usr/sbin/sysctl", "-n", "vm.swapusage").CombinedOutput()
	if err != nil {
		return 0, 0, fmt.Errorf("sysctl vm.swapusage: %v: %s", err, strings.TrimSpace(string(out)))
	}
	swap, err := swapUsed(string(out))
	if err != nil {
		return 0, 0, err
	}
	return float64(fs.Bavail) * float64(fs.Bsize) / (1 << 30), swap, nil
}

// loadAvg reads the 1-minute load from sysctl vm.loadavg ("{ 6.02 5.81 5.40 }").
func loadAvg() (float64, error) {
	out, err := exec.Command("/usr/sbin/sysctl", "-n", "vm.loadavg").CombinedOutput()
	if err != nil {
		return 0, fmt.Errorf("sysctl vm.loadavg: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return parseLoad(string(out))
}

func parseLoad(s string) (float64, error) {
	f := strings.Fields(strings.Trim(strings.TrimSpace(s), "{}"))
	if len(f) == 0 {
		return 0, fmt.Errorf("sysctl vm.loadavg: no load in %q", strings.TrimSpace(s))
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, fmt.Errorf("sysctl vm.loadavg: %v", err)
	}
	return v, nil
}

// swapUsed reads "used = 15997.06M" (or G) from sysctl vm.swapusage, in GB.
func swapUsed(s string) (float64, error) {
	m := swapRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("sysctl vm.swapusage: no used amount in %q", strings.TrimSpace(s))
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, err
	}
	if m[2] == "M" {
		n /= 1024
	}
	return n, nil
}

// toolChecks asks each tool the team needs for an answer that needs its login or daemon where it has one.
var toolChecks = map[string][]string{
	"cmux":   {"cmux", "ping"},
	"gh":     {"gh", "auth", "status", "--active"},
	"az":     {"az", "account", "show", "--query", "id", "-o", "tsv"},
	"bun":    {"bun", "--version"},
	"docker": {"docker", "version", "--format", "{{.Server.Version}}"},
}

var toolWait = 10 * time.Second

// tools runs the checks at once and gives each tool's failure, or nil; a failure names the 1-minute load (Crius 10-23
// 22:36: az and gh missed the 10 s once under load 100-180 on 14 cores and answered in a second on a recheck). A miss
// wakes Crius only on its second run in a row, as every failed look does (wakewatch looks.go).
func tools() map[string]error {
	res := ask(toolChecks)
	for name, err := range res {
		if err != nil {
			res[name] = fmt.Errorf("%v (1-min load %s)", err, load())
		}
	}
	return res
}

// load is the 1-minute load average, or why it is not known.
func load() string {
	out, err := exec.Command("/usr/sbin/sysctl", "-n", "vm.loadavg").Output() // "{ 1.62 1.80 1.94 }"
	if f := strings.Fields(string(out)); err == nil && len(f) > 1 {
		return f[1]
	}
	return fmt.Sprintf("unknown (%v)", err)
}

// ask runs the checks at once and gives each tool's failure, or nil.
func ask(checks map[string][]string) map[string]error {
	res := map[string]error{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, c := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), toolWait)
			defer cancel()
			cmd := exec.CommandContext(ctx, c[0], c[1:]...)
			cmd.WaitDelay = time.Second // a killed tool's children may hold its output open
			out, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				err = fmt.Errorf("%s: no answer in %v", strings.Join(c, " "), toolWait)
			} else if err != nil {
				// the whole answer on one line: cmux says "No live cmux socket found. Tried:" on its first line and the paths
				// on the next ones, and the last line alone hid that cmux was closed (review of 5f2527c, P1-1)
				err = fmt.Errorf("%s: %v: %s", strings.Join(c, " "), err, strings.Join(strings.Fields(string(out)), " "))
			}
			mu.Lock()
			res[name] = err
			mu.Unlock()
		}()
	}
	wg.Wait()
	return res
}

// toolPath adds the folders the team's tools live in to launchd's short PATH (/usr/bin:/bin and cmux's folder).
func toolPath() string {
	home, _ := os.UserHomeDir()
	return os.Getenv("PATH") + ":/opt/homebrew/bin:/usr/local/bin:" + filepath.Join(home, ".bun", "bin")
}

// signinWait: a read of the sign-in watch (a `claude auth status`, a login or a spool, on a remote machine over ssh) that
// gives no answer in this long could not be read.
const signinWait = 20 * time.Second

// signinStatus runs `claude auth status` of one account on its machine and gives its stdout (JSON). Only the CLI's status
// output is read: never a credentials file or keychain value.
func signinStatus(a wakewatch.Account) ([]byte, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	if a.Host != "" {
		return onHost(a.Host, a.Remote("status"))
	}
	abs := func(p string) string { return filepath.Join(home, strings.TrimPrefix(p, "~/")) }
	ctx, cancel := context.WithTimeout(context.Background(), signinWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, abs(wakewatch.MacClaude), "auth", "status")
	cmd.Env = append(os.Environ(), "CLAUDE_CONFIG_DIR="+abs(a.Dir))
	return output(ctx, cmd)
}

// onHost runs a shell command on a remote machine through its ssh wrapper (wakewatch.Remotes) and gives its stdout.
func onHost(host, command string) ([]byte, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	r, ok := wakewatch.Remotes[host]
	if !ok {
		return nil, fmt.Errorf("no ssh wrapper for machine %q", host)
	}
	ctx, cancel := context.WithTimeout(context.Background(), signinWait)
	defer cancel()
	args := []string{"-o", "BatchMode=yes"}
	if r.Target != "" {
		args = append(args, r.Target)
	}
	cmd := exec.CommandContext(ctx, filepath.Join(home, strings.TrimPrefix(r.SSH, "~/")), append(args, command)...)
	return output(ctx, cmd)
}

// errNoAnswer marks a command output gave up on: it ran past its time.
var errNoAnswer = errors.New("no answer")

// output runs cmd and gives its stdout; a failure names the last line of its stderr.
func output(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	cmd.WaitDelay = time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%w in %v", errNoAnswer, signinWait)
	}
	if err != nil {
		lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
		return nil, fmt.Errorf("%v: %s", err, strings.TrimSpace(lines[len(lines)-1]))
	}
	return out, nil
}

// loginOf gives the login of one account's config dir: quota.LoginOf on the Mac, wakewatch.LoginRemote elsewhere. Only
// the hash of the account id is read back: never the id, a token or an email.
func loginOf(a wakewatch.Account) (string, error) {
	if a.Host == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return quota.LoginOf(filepath.Join(home, strings.TrimPrefix(a.Dir, "~/")))
	}
	b, err := onHost(a.Host, wakewatch.LoginRemote(a.Dir))
	return strings.TrimSpace(string(b)), err
}

// spool gives a machine's statusline quota spool: the Mac's file, or the remote one's newest lines (none when it keeps none).
func spool(host string) ([]byte, error) {
	if host == "" {
		return os.ReadFile(filepath.Join(store.Home(), "spool", "quota.jsonl"))
	}
	return onHost(host, wakewatch.SpoolRemote)
}
