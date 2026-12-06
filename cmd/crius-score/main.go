// Command crius-score prints, per team (bus project) and ISO week, the checked results, the share of DONE claims a
// check backs, tokens and quota per checked result, owner asks and escapes (package score). It reads the Crius home
// only, never writes it.
//
//	crius-score [--weeks N] [--json]
//
// Exit codes: 0 printed, 1 failed, 2 bad arguments.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/orzazade/crius/internal/score"
	"github.com/orzazade/crius/internal/store"
)

func main() {
	os.Exit(run(store.Home(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(home string, args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("crius-score", flag.ContinueOnError)
	fs.SetOutput(errw)
	weeks := fs.Int("weeks", 4, "show the newest N ISO weeks (0: all); the totals cover every week")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		if err == nil {
			fmt.Fprintln(errw, "crius-score: no arguments besides --weeks and --json")
		}
		return 2
	}
	if err := score.Report(home, score.Options{Weeks: *weeks, JSON: *asJSON}, out); err != nil {
		fmt.Fprintln(errw, "crius-score:", err)
		return 1
	}
	return 0
}
