package wakewatch

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/store"
)

// 12-06 00:06: "week UNKNOWN max1 (login d94b4cce88d8): last measured 27h ago at 30%" while crius-rec quota showed max1 at
// 78% from a T3 sample 3 min old. T3 threads have no statusline: their samples are in the store only (ingest's T3 reader),
// and the week watch read the statusline spools alone. A T3 sample of the login counts as a measurement.
func TestAT3SampleInTheStoreMeasuresTheLoginsWeek(t *testing.T) {
	withThirdLogin(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	at, reset := signinNow.Add(-3*time.Minute), time.Unix(1795323600, 0) // the login's week, as its spool lines say
	for _, q := range []string{
		"insert into quota (source_key, ts, account, session, epoch, seven_day_pct, sample_kind, login)" +
			" values ('t3quota:fake1', '" + at.UTC().Format(time.RFC3339) + "', 'max', 's-fake', " +
			strconv.FormatInt(reset.Unix(), 10) + ", 78, 't3', '0f3b07b4c7f2')",
		"insert into quota_response (source_key, responded) values ('t3quota:fake1', 1)",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	w := weekWatch(t, home, nil, nil)
	for _, name := range []string{"third", "legion-third"} {
		if r := rowOf(t, w, name); r.Week != WeekOK || r.WeekPct != 78 {
			t.Errorf("%s: week %s %v%% (%s), want OK at 78%% from the T3 sample 3 min old", name, r.Week, r.WeekPct, r.WeekWhy)
		}
	}
}

// A store that cannot be read is a source unread, said with the rest, never "no T3 sample".
func TestAnUnreadableStoreIsAnUnreadSource(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "state", "record.db"), []byte("not a database, made up for the test"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := weekWatch(t, home, nil, nil); w.Unread["mac T3 samples"] == "" {
		t.Fatalf("Unread = %v, want the store named", w.Unread)
	}
}
