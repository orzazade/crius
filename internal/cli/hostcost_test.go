package cli

import (
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/quota"
	"github.com/orzazade/crius/internal/store"
)

// journal makes a crius-host journal at path with the columns the digest reads, then runs stmts in it.
func journal(t *testing.T, path string, stmts ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", store.URI(path, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range append([]string{
		"create table routine (id integer primary key, team text not null, name text not null)",
		"create table step (id integer primary key, team text not null, state text not null default 'ready'," +
			" attempt integer not null default 0, created_at integer not null, routine_id integer)",
	}, stmts...) {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(s, err)
		}
	}
}

// 12-12 (owner): the 09:00/18:00 digest shows what background work costs: per crius-host routine, the steps of the last
// 24 h and the model sessions they started (attempt >= 1), done and failed; manual steps (no routine) as team/manual.
// Quota is per Max account, as accounts are shared by every routine.
func TestHostCostCountsEachRoutinesStepsOfTheLast24h(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "journal.db")
	in := func(ago time.Duration) int64 { return now.Add(-ago).Unix() }
	journal(t, path,
		"insert into routine (id, team, name) values (1, 'crius-next', 'nightly-status'), (2, 'falcon-cards', 'card-sort')",
		"insert into step (team, state, attempt, created_at, routine_id) values"+
			" ('crius-next', 'done', 1, "+itoa(in(time.Hour))+", 1),"+
			" ('crius-next', 'failed', 3, "+itoa(in(23*time.Hour))+", 1),"+
			" ('crius-next', 'ready', 0, "+itoa(in(time.Minute))+", 1),"+
			" ('crius-next', 'done', 1, "+itoa(in(25*time.Hour))+", 1),"+ // older than 24 h: not counted
			" ('crius-next', 'done', 1, "+itoa(in(2*time.Hour))+", null),"+
			" ('falcon-cards', 'running', 1, "+itoa(in(3*time.Hour))+", 2)")
	q := []quota.SevenChange{
		{Login: "a", Name: "max1", Now: 41, NowAt: now.Add(-time.Hour), Then: 18, ThenAt: now.Add(-25 * time.Hour)},
		{Login: "b", Name: "max3", Now: 5, NowAt: now.Add(-time.Hour), Then: 70, ThenAt: now.Add(-23 * time.Hour), Reset: true},
		{Login: "c", Name: "max2", Now: 30, NowAt: now.Add(-30 * time.Hour), Then: 30, ThenAt: now.Add(-30 * time.Hour)},
	}
	md, err := hostCost(path, q, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## crius-host cost (last 24 h)\n",
		"- crius-next/manual: 1 steps, 1 model sessions, 1 done, 0 failed\n",
		"- crius-next/nightly-status: 3 steps, 2 model sessions, 1 done, 1 failed\n",
		"- falcon-cards/card-sort: 1 steps, 1 model sessions, 0 done, 0 failed\n",
		"per Max account, not per routine",
		"- max1: +23 points (7d 18% at 12-11 08:00, 41% at 12-12 08:00)\n",
		"- max3: window reset in between (7d 70% at 12-11 10:00, 5% at 12-12 08:00)\n",
		"- max2: no reading in the last 24 h (newest 7d 30% at 12-11 03:00)\n",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("section lacks %q:\n%s", want, md)
		}
	}
	if strings.Index(md, "crius-next/manual") > strings.Index(md, "crius-next/nightly-status") {
		t.Errorf("rows not sorted by team/routine:\n%s", md)
	}
}

// A journal that cannot be read is a loud line, never an empty section that reads as zero cost; a missing journal too.
func TestHostCostSaysLoudlyWhenTheJournalCannotBeRead(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	garbage := filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(garbage, []byte("not a database, long enough to be read as a header page...................."), 0o600); err != nil {
		t.Fatal(err)
	}
	noStep := filepath.Join(dir, "nostep.db")
	journal(t, noStep, "drop table step")
	for name, path := range map[string]string{"missing": filepath.Join(dir, "none.db"), "garbage": garbage, "no step table": noStep} {
		md, err := hostCost(path, nil, now)
		if err == nil || !strings.Contains(md, "## crius-host cost (last 24 h)\n") || !strings.Contains(md, "cannot read crius-host journal: ") {
			t.Errorf("%s: want the loud line and an error, got err %v:\n%s", name, err, md)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "none.db")); err == nil {
		t.Error("reading a missing journal created it")
	}

	// the digest reads <home>/host/journal.db: a home without one says so, and the report is partial
	home := findStore(t)
	rc, out := run("digest")
	if rc != exitPartial || !strings.Contains(out, "cannot read crius-host journal: ") || !strings.Contains(out, filepath.Join(home, "host", "journal.db")) {
		t.Fatalf("digest without a journal: rc %d, want %d and the loud line naming the path:\n%s", rc, exitPartial, out)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
