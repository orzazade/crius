package ingest

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/quota"
)

// hostCopy writes the sign-in sweep's copy of host's spool as the sweep does: the whole copy, renamed into place.
func (x *ic) hostCopy(host string, ls ...quota.Line) {
	x.t.Helper()
	var b strings.Builder
	for _, l := range ls {
		j, err := json.Marshal(l)
		if err != nil {
			x.t.Fatal(err)
		}
		b.Write(append(j, '\n'))
	}
	if err := quota.SaveHostSpool(x.home, host, []byte(b.String()), nil, qNow); err != nil {
		x.t.Fatal(err)
	}
}

func (x *ic) quotaByHost() string {
	x.t.Helper()
	var out []string
	for _, r := range x.q("select host, count(*) from quota group by host order by host") {
		out = append(out, r[0]+"="+r[1])
	}
	return strings.Join(out, " ")
}

func loginAt(login string, at time.Time, seven float64, reset time.Time) quota.Line {
	l := sampleAt("s-"+login, at, seven, reset)
	l.Login = login
	return l
}

// B2: the other machines' spool copies (spool/hosts/<host>.jsonl) land in `quota` with their host, so the record
// store holds every machine's samples. The copy is rewritten whole every sweep (a new file, and a sliding tail once
// the remote spool passes its line limit): a re-read adds nothing, and a copy that grew adds only its new lines.
func TestHostSpoolCopiesLandInQuotaWithTheirHost(t *testing.T) {
	x := quotaCase(t)
	reset := qNow.Add(48 * time.Hour)
	x.spool(loginAt("aaaa1111bbbb", qNow.Add(-50*time.Minute), 30, reset))
	l1 := loginAt("aaaa1111bbbb", qNow.Add(-40*time.Minute), 55, reset)
	l2 := loginAt("cccc2222dddd", qNow.Add(-30*time.Minute), 12, reset)
	x.hostCopy("legion", l1, l2)
	x.hostCopy("thinkpad", loginAt("cccc2222dddd", qNow.Add(-20*time.Minute), 14, reset))
	x.run()
	if got := x.quotaByHost(); got != "legion=2 mac=1 thinkpad=1" {
		t.Fatalf("rows per host after the first run: %s", got)
	}
	x.hostCopy("legion", l1, l2) // the next sweep: same lines, a new file
	x.run()
	if got := x.quotaByHost(); got != "legion=2 mac=1 thinkpad=1" {
		t.Fatalf("a re-read copy must add nothing: %s", got)
	}
	l3 := loginAt("aaaa1111bbbb", qNow.Add(-10*time.Minute), 61, reset)
	x.hostCopy("legion", l1, l2, l3)
	x.run()
	if got := x.quotaByHost(); got != "legion=3 mac=1 thinkpad=1" {
		t.Fatalf("a grown copy adds only its new line: %s", got)
	}
	l4 := loginAt("aaaa1111bbbb", qNow.Add(-5*time.Minute), 63, reset)
	x.hostCopy("legion", l2, l3, l4) // the tail slid past l1
	x.run()
	if got := x.quotaByHost(); got != "legion=4 mac=1 thinkpad=1" {
		t.Fatalf("a slid tail adds only its new line: %s", got)
	}
	if got := x.q("select count(*) from account_seen")[0][0]; got != "1" {
		t.Fatalf("account_seen is the Mac's sessions only, got %s rows", got)
	}
}

// One answer per login, with no double count: the report built from the store (now holding every machine's rows) gives
// each login the window the sweep reads from all machines' lines (quota.Weeks),
// and WithHosts adds only the copy's lines the store does not hold yet.
// The Mac-wide figures (last sample, its 7d share) stay the Mac's own.
func TestReportFromStoreMatchesTheSweepAcrossHosts(t *testing.T) {
	x := quotaCase(t)
	reset := qNow.Add(48 * time.Hour)
	mac := loginAt("aaaa1111bbbb", qNow.Add(-50*time.Minute), 30, reset)
	remote := []quota.Line{
		loginAt("aaaa1111bbbb", qNow.Add(-40*time.Minute), 96, reset),
		loginAt("cccc2222dddd", qNow.Add(-30*time.Minute), 12, reset),
	}
	x.spool(mac)
	x.hostCopy("legion", remote...)
	x.run()
	rep := x.report()
	sweep := quota.Weeks(append([]quota.Line{mac}, remote...), qNow)
	merged, _, _ := rep.WithHosts(x.home, nil)
	for _, r := range []*quota.Report{rep, merged} {
		for _, login := range []string{"aaaa1111bbbb", "cccc2222dddd"} {
			v, w := r.Account(login), sweep[login]
			if v == nil {
				t.Fatalf("%s: not in the report", login)
			}
			if v.SevenPct != w.SevenPct || !v.Reset.Equal(w.Reset) || !v.Ended.Equal(w.Ended) || !v.SevenAt.Equal(w.SevenAt) {
				t.Fatalf("%s: report 7d %v at %v reset %v ended %v; sweep %v %v %v %v", login, v.SevenPct, v.SevenAt,
					v.Reset, v.Ended, w.SevenPct, w.SevenAt, w.Reset, w.Ended)
			}
		}
		if len(r.Accounts) != 2 {
			t.Fatalf("one row per login, got %d", len(r.Accounts))
		}
	}
	// A line the sweep copied after the last ingest counts before the next one (Pick and the guards read it at once).
	x.hostCopy("legion", append(remote, loginAt("aaaa1111bbbb", qNow.Add(-5*time.Minute), 98, reset))...)
	if v, _, _ := rep.WithHosts(x.home, nil); v.Account("aaaa1111bbbb").SevenPct != 98 {
		t.Fatalf("a line not yet ingested is read from the copy: got %v", v.Account("aaaa1111bbbb").SevenPct)
	}
	if rep.SevenPct != 30 || !rep.LastSample.Equal(qNow.Add(-50*time.Minute)) {
		t.Fatalf("Mac-wide figures are the Mac's: 7d %v last %v", rep.SevenPct, rep.LastSample)
	}
}

// A tail that slid is read on from the last line read, wherever it now sits: the lines before it are not read again
// (the Legion's copy is up to 20000 lines, read every run), and a bad line among them is warned about once.
func TestASlidHostCopyIsReadOnFromItsLastLine(t *testing.T) {
	x := quotaCase(t)
	reset := qNow.Add(48 * time.Hour)
	l1 := loginAt("aaaa1111bbbb", qNow.Add(-40*time.Minute), 55, reset)
	l2 := loginAt("aaaa1111bbbb", qNow.Add(-30*time.Minute), 56, reset)
	l3 := loginAt("aaaa1111bbbb", qNow.Add(-20*time.Minute), 57, reset)
	bad := quota.Line{TS: iso(qNow.Add(-35 * time.Minute)), Kind: "change", RL: true} // no session: ingest refuses it
	x.hostCopy("legion", l1, bad, l2)
	if st := x.run(); len(grepAlerts(st.Warnings, "bad quota line")) != 1 {
		t.Fatalf("the bad line is warned about on its first read: %q", st.Warnings)
	}
	x.hostCopy("legion", bad, l2, l3) // the tail slid past l1
	st := x.run()
	if w := grepAlerts(st.Warnings, "bad quota line"); len(w) != 0 {
		t.Fatalf("a bad line already read is warned about again: %q", w)
	}
	if got := x.q("select rows from coverage where source = 'quota-host'")[0][0]; got != "4" {
		t.Fatalf("lines read in all: want 3 then 1 (only l3), got %s", got)
	}
	if got := x.quotaByHost(); got != "legion=3" {
		t.Fatalf("rows: %s", got)
	}
}

// Only the machines the sweep copies (quota.RemoteHosts) are read: a stray copy in spool/hosts/ (a mac.jsonl, a
// machine no longer swept) files nothing, so it cannot double the Mac's rows.
func TestOnlyTheSweptMachinesCopiesAreFiled(t *testing.T) {
	x := quotaCase(t)
	reset := qNow.Add(48 * time.Hour)
	mac := loginAt("aaaa1111bbbb", qNow.Add(-50*time.Minute), 30, reset)
	x.spool(mac)
	x.hostCopy("mac", mac)
	x.hostCopy("legion", loginAt("aaaa1111bbbb", qNow.Add(-40*time.Minute), 55, reset))
	x.run()
	if got := x.quotaByHost(); got != "legion=1 mac=1" {
		t.Fatalf("rows per host: %s", got)
	}
}

// A copy whose last line read comes again later (L, A, B, L' with L' the same bytes as L) is read on from the first
// L: A and B are filed, not skipped for good. A re-read of what follows adds nothing (rows are keyed by content).
func TestARepeatedLastLineDoesNotSkipTheLinesBetween(t *testing.T) {
	x := quotaCase(t)
	reset := qNow.Add(48 * time.Hour)
	l := loginAt("aaaa1111bbbb", qNow.Add(-40*time.Minute), 55, reset)
	a := loginAt("aaaa1111bbbb", qNow.Add(-30*time.Minute), 56, reset)
	b := loginAt("aaaa1111bbbb", qNow.Add(-20*time.Minute), 57, reset)
	x.hostCopy("legion", l)
	x.run()
	x.hostCopy("legion", l, a, b, l)
	x.run()
	if got := x.quotaByHost(); got != "legion=3" {
		t.Fatalf("the lines between the repeated line are skipped: %s", got)
	}
	x.run()
	if got := x.quotaByHost(); got != "legion=3" {
		t.Fatalf("a re-read adds nothing: %s", got)
	}
}
