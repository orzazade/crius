package wakewatch

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/store"
)

// t3Store writes a store in home with one T3 sample of the third login 3 min before signinNow at 78%, in the login's week
// as its spool lines say; responded: whether its response row is there (a T3 sample comes with a response).
func t3Store(t *testing.T, home string, responded bool) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	qs := []string{"insert into quota (source_key, ts, account, session, epoch, seven_day_pct, sample_kind, login)" +
		" values ('t3quota:fake1', '" + signinNow.Add(-3*time.Minute).UTC().Format(time.RFC3339) + "', 'max', 's-fake', " +
		strconv.FormatInt(1795323600, 10) + ", 78, 't3', '0f3b07b4c7f2')"}
	if responded {
		qs = append(qs, "insert into quota_response (source_key, responded) values ('t3quota:fake1', 1)")
	}
	for _, q := range qs {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// 12-06 00:06: "week UNKNOWN max1 (login d94b4cce88d8): last measured 27h ago at 30%" while crius-rec quota showed max1 at
// 78% from a T3 sample 3 min old. T3 threads have no statusline: their samples are in the store only (ingest's T3 reader),
// and the week watch read the statusline spools alone. A T3 sample of the login counts as a measurement; one with no
// response row measured nothing.
func TestAT3SampleInTheStoreMeasuresTheLoginsWeek(t *testing.T) {
	for _, responded := range []bool{true, false} {
		t.Run("responded "+strconv.FormatBool(responded), func(t *testing.T) {
			withThirdLogin(t)
			home := t.TempDir()
			t3Store(t, home, responded)
			w := weekWatch(t, home, nil, nil)
			for _, name := range []string{"third", "legion-third"} {
				r := rowOf(t, w, name)
				switch {
				case responded && (r.Week != WeekOK || r.WeekPct != 78):
					t.Errorf("%s: week %s %v%% (%s), want OK at 78%% from the T3 sample 3 min old", name, r.Week, r.WeekPct, r.WeekWhy)
				case !responded && (r.Week != WeekUnknown || !strings.Contains(r.WeekWhy, "last measured 12h ago")):
					t.Errorf("%s: week %s (%s), want UNKNOWN: a T3 line with no response measured nothing", name, r.Week, r.WeekWhy)
				}
			}
		})
	}
}

// A store that cannot be read is a source unread, said with the rest, never "no T3 sample"; its hand check reads the store.
func TestAnUnreadableStoreIsAnUnreadSource(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "state", "record.db"), []byte("not a database, made up for the test"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := weekWatch(t, home, nil, nil); w.Unread[t3Source] == "" {
		t.Fatalf("Unread = %v, want the store named", w.Unread)
	}
	if s := spoolShell(t3Source); !strings.Contains(s, "record.db") {
		t.Errorf("hand check %q, want one that reads the store", s)
	}
}

// 12-06 00:14: "week UNKNOWN max3 (login c07a2a080f26): its week reset 12-05 14:00; no sample since", and nothing had run
// on max3 in the Mac store since the reset. A week with no sample after its reset is measured by a T3 sample in the store;
// it is near 0% (said so, no look asked) only when nothing can have run on it: every dir on the Mac, a fresh store with no
// request on it and none on no known login since the reset (review of 92e2681: max3 also has Legion and ThinkPad dirs,
// and a daemon on a shared transcript folder runs on no known login every 30 min). Else it stays not known and says why.
func TestAWeekAfterItsResetIsMeasuredByT3OrSaidIdle(t *testing.T) {
	oldReset := time.Unix(1795323600, 0) // the third login's week in the fixture spools
	now := oldReset.Add(2 * time.Hour)
	at := func(d time.Duration) string { return oldReset.Add(d).UTC().Format("2006-01-02T15:04:05.000Z") } // the store's form
	req := func(id, session string, d time.Duration) string {
		return "insert into request (request_id, session, ts_first, ts_last) values ('" + id + "', '" + session + "', '" + at(d) + "', '" + at(d) + "')"
	}
	const onThird = "insert into t3_session (session, login) values ('s-fake', '0f3b07b4c7f2')"
	for _, c := range []struct {
		name      string
		remote    bool          // the login also has a Legion dir
		heartbeat time.Duration // ingest's heartbeat this long before now
		rows      []string
		week      string
		why       string // in WeekWhy
		alert     string // in the alert
	}{
		{"a T3 sample since the reset", false, time.Minute, []string{
			"insert into quota (source_key, ts, account, session, epoch, seven_day_pct, sample_kind, login) values ('t3quota:f2', '" +
				at(time.Hour) + "', 'max', 's-fake', " + strconv.FormatInt(oldReset.Add(7*24*time.Hour).Unix(), 10) + ", 12, 't3', '0f3b07b4c7f2')",
			"insert into quota_response (source_key, responded) values ('t3quota:f2', 1)",
		}, WeekOK, "measured", ""},
		{"nothing ran since the reset", false, time.Minute, []string{onThird, req("r-1", "s-fake", -time.Hour)},
			WeekUnknown, "nothing ran on it since", "near 0%"},
		{"a request since the reset, no sample", false, time.Minute, []string{onThird, req("r-1", "s-fake", time.Hour)},
			WeekUnknown, "a request ran on it since", "look at a tab's statusline"},
		{"a request in the reset's own second", false, time.Minute, []string{onThird, req("r-1", "s-fake", 400*time.Millisecond)},
			WeekUnknown, "a request ran on it since", "look at a tab's statusline"},
		{"a dir on another machine", true, time.Minute, []string{onThird, req("r-1", "s-fake", -time.Hour)},
			WeekUnknown, "other machines' runs are not read", "look at a tab's statusline"},
		{"a run on no known login since", false, time.Minute, []string{onThird, req("r-1", "s-fake", -time.Hour), req("r-2", "s-daemon", time.Hour)},
			WeekUnknown, "a run on no known login came", "look at a tab's statusline"},
		{"ingest not current", false, time.Hour, []string{onThird, req("r-1", "s-fake", -time.Hour)},
			WeekUnknown, "no sample since", "look at a tab's statusline"},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := Accounts
			Accounts = append(append([]Account{}, old...), Account{"third", "", "~/.claude-third"})
			if c.remote {
				Accounts = append(Accounts, Account{"legion-third", "legion", "~/.claude-third"})
			}
			t.Cleanup(func() { Accounts = old })
			home := t.TempDir()
			if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
				t.Fatal(err)
			}
			hb := filepath.Join(home, "heartbeat")
			if err := os.WriteFile(hb, []byte("made up"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(hb, now.Add(-c.heartbeat), now.Add(-c.heartbeat)); err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(home)
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range c.rows {
				if _, err := db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			db.Close()
			w := Signins(SigninReads{Status: reads(t, nil), Login: logins(nil), Spool: spools(t, nil)}, home, now)
			r := rowOf(t, w, "third")
			if r.Week != c.week || !strings.Contains(r.WeekWhy, c.why) || r.Idle != (c.alert == "near 0%") {
				t.Fatalf("week %s idle %v (%s), want %s with %q", r.Week, r.Idle, r.WeekWhy, c.week, c.why)
			}
			if c.alert != "" {
				if a := weekAlert([]SigninRow{r}, time.UTC); !strings.Contains(a, c.alert) || r.Idle && strings.Contains(a, "look at") {
					t.Errorf("alert %q, want %q", a, c.alert)
				}
			}
		})
	}
}

// With a spool not read, a line of the login may be there: no "nothing ran" claim.
func TestNoIdleClaimWhileASpoolIsUnread(t *testing.T) {
	old := Accounts
	Accounts = append(append([]Account{}, old...), Account{"third", "", "~/.claude-third"})
	t.Cleanup(func() { Accounts = old })
	now := time.Unix(1795323600, 0).Add(2 * time.Hour)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "heartbeat"), []byte("made up"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(home, "heartbeat"), now, now); err != nil {
		t.Fatal(err)
	}
	w := Signins(SigninReads{Status: reads(t, nil), Login: logins(nil), Spool: spools(t, map[string]string{"thinkpad": "err:ssh: timed out"})}, home, now)
	if r := rowOf(t, w, "third"); r.Idle || strings.Contains(r.WeekWhy, "nothing ran") {
		t.Fatalf("Idle %v (%s), want no idle claim with the ThinkPad spool unread", r.Idle, r.WeekWhy)
	}
}

// No store at all (a fresh heartbeat, every spool read): nothing is known of the requests, so nothing ran is not claimed.
func TestNoIdleClaimWithoutAStore(t *testing.T) {
	old := Accounts
	Accounts = append(append([]Account{}, old...), Account{"third", "", "~/.claude-third"})
	t.Cleanup(func() { Accounts = old })
	now := time.Unix(1795323600, 0).Add(2 * time.Hour)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "heartbeat"), []byte("made up"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(home, "heartbeat"), now, now); err != nil {
		t.Fatal(err)
	}
	if r := rowOf(t, Signins(SigninReads{Status: reads(t, nil), Login: logins(nil), Spool: spools(t, nil)}, home, now), "third"); r.Idle {
		t.Fatalf("Idle with no store (%s)", r.WeekWhy)
	}
}
