package main

import (
	"context"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/store"
	"github.com/orzazade/crius/internal/wakewatch"
)

// betsCmd runs the bet stall check dry (wakewatch.BetsDry): one row per bet lead, sent nowhere, no state kept. -now
// looks as of an earlier minute (bus lines and commits after it are not counted), to replay a past stall.
func betsCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	at := fs.String("now", "", "look as of this local minute, YYYY-MM-DDTHH:MM")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: crius-wakewatch bets [-now YYYY-MM-DDTHH:MM]")
		return 2
	}
	now := time.Now()
	if *at != "" {
		t, err := time.ParseInLocation("2006-01-02T15:04", *at, time.Local)
		if err != nil {
			fmt.Fprintln(stderr, "crius-wakewatch bets: -now:", err)
			return 2
		}
		now = t
	}
	rows := wakewatch.BetsDry(wakewatch.Deps{Home: store.Home(), Now: now, LastCommit: lastCommit, BetRemote: betRemote})
	fmt.Fprintln(stdout, strings.Join(rows, "\n"))
	fmt.Fprintf(stdout, "as of %s; nothing sent\n", now.Format("2006-01-02 15:04"))
	for _, r := range rows {
		if strings.HasPrefix(r, "UNREAD ") {
			return 1
		}
	}
	return 0
}

// lastCommit gives when repo's newest commit on a local branch was made, at or before until (zero when none). The path
// must be the top of its own git repo: git would otherwise read a repo above it (the home folder may be one), and a
// commit there would hide a stall.
// "<repo>#<pattern>" counts only the branches matching pattern (crius-next/*): a repo shared with other teams.
func lastCommit(repo string, until time.Time) (time.Time, error) {
	repo, pattern, _ := strings.Cut(repo, "#")
	branches := "--branches"
	if pattern != "" {
		branches = "--branches=" + pattern
	}
	top, err := gitIn(repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return time.Time{}, fmt.Errorf("git -C %s rev-parse: %v: %s", repo, err, strings.TrimSpace(string(top)))
	}
	want, err := os.Stat(repo)
	if err != nil {
		return time.Time{}, err
	}
	got := strings.TrimSpace(string(top))
	if fi, err := os.Stat(got); err != nil || !os.SameFile(fi, want) { // the same folder, whatever case or link names it
		return time.Time{}, fmt.Errorf("%s is not the top of a git repo (git finds %s)", repo, got)
	}
	out, err := gitIn(repo, "log", branches, "-1", "--format=%ct", "--until="+until.Format(time.RFC3339))
	if err != nil {
		return time.Time{}, fmt.Errorf("git -C %s log: %v: %s", repo, err, strings.TrimSpace(string(out)))
	}
	s := strings.TrimSpace(string(out))
	if s == "" {
		return time.Time{}, nil
	}
	sec, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("git -C %s log: %q is no time", repo, s)
	}
	return time.Unix(sec, 0), nil
}

// gitWait is the most one git call of lastCommit may take: a repo on a hung disk must not stop the 5-min run.
var gitWait = 20 * time.Second

// gitIn runs git in repo, killed after gitWait; a call that runs out of time is an error that says so.
func gitIn(repo string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	cmd.WaitDelay = time.Second // a child that keeps the output open must not hold the run either
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		err = fmt.Errorf("no answer in %s: %w", gitWait, ctx.Err())
	}
	return out, err
}

// betRemote reads a bet on a box (wakewatch.BetRemote): one call over its ssh wrapper, within onHost's time limit.
func betRemote(host string, r wakewatch.BetRead) (wakewatch.BetFound, error) {
	out, err := onHost(host, betScript(r))
	if err != nil {
		return wakewatch.BetFound{}, err
	}
	return parseBetOut(out, r)
}

// betRecords is how many lines betScript prints before its end line: one per GOAL, one for the bus, one per repo.
func betRecords(r wakewatch.BetRead) int { return len(r.Goals) + 1 + len(r.Repos) }

// betScript is the sh script a box runs for a BetRead. It prints one line per part, in order: "goal <text>", "bus <the
// senders' newest 50 lines>", "repo <newest commit, unix seconds, or nothing>", each text in base64, then "end". A part
// it cannot read prints "err <what, in base64>" in its place. The bus lines are picked on the box (the third word, the
// sender, is one asked for), and only lines stamped at or before Until (a -now replay must not lose its lines behind
// newer ones): a whole live log over ssh every 5 min would be megabytes. A stamp ending in Z is compared in UTC, the
// others in the Mac's time zone, which the boxes share.
func betScript(r wakewatch.BetRead) string {
	var b strings.Builder
	b.WriteString(`b64() { base64 | tr -d '\n'; }; say() { printf '%s %s\n' "$1" "$(printf '%s' "$2" | b64)"; }` + "\n")
	for _, g := range r.Goals {
		fmt.Fprintf(&b, "f=%s; if t=$(cat -- \"$f\" 2>&1); then say goal \"$t\"; else say err \"$t\"; fi\n", boxPath(g))
	}
	fmt.Fprintf(&b, "f=%s; if [ -f \"$f\" ] && [ -r \"$f\" ] && t=$(awk -v w=%s -v u=%s -v uz=%s 'BEGIN { n = split(w, a, \" \"); for (i = 1; i <= n; i++) k[a[i]] = 1 } "+
		"(tolower($3) in k) && ($1 ~ /Z$/ ? substr($1, 1, 16) <= uz : $1 <= u)' \"$f\"); "+
		"then say bus \"$(printf '%%s\\n' \"$t\" | tail -n 50)\"; else say err \"$f: $(ls -l -- \"$f\" 2>&1)\"; fi\n",
		boxPath(r.Bus), sq(strings.Join(r.Senders, " ")), sq(r.Until.In(time.Local).Format("2006-01-02T15:04")), sq(r.Until.UTC().Format("2006-01-02T15:04")))
	for _, repo := range r.Repos {
		fmt.Fprintf(&b, "r=%s; if top=$(git -C \"$r\" rev-parse --show-toplevel 2>&1); then "+
			"if [ \"$(cd \"$r\" && pwd -P)\" = \"$(cd \"$top\" && pwd -P)\" ]; then "+
			"if c=$(git -C \"$r\" log --branches -1 --format=%%ct %s 2>&1); then say repo \"$c\"; else say err \"$r: git log: $c\"; fi; "+
			"else say err \"$r is not the top of a git repo (git finds $top)\"; fi; "+
			"else say err \"$r: $top\"; fi\n", boxPath(repo), sq("--until="+r.Until.Format(time.RFC3339)))
	}
	b.WriteString("printf 'end\\n'\n")
	return b.String()
}

// boxPath is a path as sh on the box reads it: "~/" is its $HOME, the rest quoted.
func boxPath(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return `"$HOME"/` + sq(rest)
	}
	return sq(p)
}

// sq quotes s for sh.
func sq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// parseBetOut reads betScript's output for r. An err line, a line it does not know, a count that does not match what was
// asked, or no end line (cut short) is an error: the bet is then unread, never judged on part of its parts.
func parseBetOut(out []byte, r wakewatch.BetRead) (wakewatch.BetFound, error) {
	got := wakewatch.BetFound{Goals: map[string]string{}}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != betRecords(r)+1 || lines[len(lines)-1] != "end" {
		return got, fmt.Errorf("the box's answer was cut short or out of shape (%d lines, want %d and an end line): %.120q", len(lines), betRecords(r)+1, out)
	}
	for i, line := range lines[:len(lines)-1] {
		kind, enc, _ := strings.Cut(line, " ")
		text, err := base64.StdEncoding.DecodeString(enc)
		if err != nil {
			return got, fmt.Errorf("the box's answer line %d: %v", i+1, err)
		}
		want := "repo"
		switch {
		case i < len(r.Goals):
			want = "goal"
		case i == len(r.Goals):
			want = "bus"
		}
		switch {
		case kind == "err":
			return got, fmt.Errorf("%s", strings.TrimSpace(string(text)))
		case kind != want:
			return got, fmt.Errorf("the box's answer line %d is %q, want %q", i+1, kind, want)
		case kind == "goal":
			got.Goals[r.Goals[i]] = string(text)
		case kind == "bus":
			if len(text) > 0 {
				got.Bus = append(text, '\n')
			}
		default:
			s := strings.TrimSpace(string(text))
			if s == "" {
				continue
			}
			sec, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return got, fmt.Errorf("git log on the box gave %q, no time", s)
			}
			if at := time.Unix(sec, 0); at.After(got.Commit) {
				got.Commit = at
			}
		}
	}
	return got, nil
}
