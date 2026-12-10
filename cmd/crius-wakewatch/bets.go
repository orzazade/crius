package main

import (
	"context"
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
	rows := wakewatch.BetsDry(wakewatch.Deps{Home: store.Home(), Now: now, LastCommit: lastCommit})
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
func lastCommit(repo string, until time.Time) (time.Time, error) {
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
	out, err := gitIn(repo, "log", "--branches", "-1", "--format=%ct", "--until="+until.Format(time.RFC3339))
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
