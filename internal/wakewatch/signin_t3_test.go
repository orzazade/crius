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
