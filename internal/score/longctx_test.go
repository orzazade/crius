package score

import (
	"math"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/orzazade/crius"
	"github.com/orzazade/crius/internal/store"
	"github.com/orzazade/crius/internal/testutil"
)

// B7: the share of list-price spend in requests whose context (fresh input + cache read + cache write) is above 100K,
// per project per ISO week. The research read about 80% team-wide; the target is under 40%.

func longCtxHome(t *testing.T) string {
	t.Helper()
	root, home := testutil.Temp(t)
	if err := store.InitLayout(home, crius.ProjectsExample); err != nil {
		t.Fatal(err)
	}
	testutil.Write(t, filepath.Join(home, "projects.toml"), `[transcripts]
work = "`+filepath.Join(root, "work")+`"
[projects.acme]
persona = "work"
accounts = ["max"]
cwd = ["/work/acme"]
repos = []
team_logs = []
artifact_dirs = []
[projects.zeta]
persona = "work"
accounts = ["max"]
cwd = ["/work/zeta"]
repos = []
team_logs = []
artifact_dirs = []
`)
	db, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Wednesday 2026-12-02 is ISO 2026-W49 in any local zone.
	for _, q := range []string{
		"insert into session (id, persona, cwd) values ('s-acme', 'work', '/work/acme'), ('s-zeta', 'work', '/work/zeta')",
		// acme: 3.00 above 100K, 1.00 at exactly 100K (not above), 1.00 at 50K: 60%
		"insert into request (request_id, session, ts_first, query_source, tok_in, tok_cache_read, tok_cache_write, cost_list_usd) values" +
			" ('a1', 's-acme', '2026-12-02T12:00:00Z', 'main', 1000, 148000, 1000, 3.0)," +
			" ('a2', 's-acme', '2026-12-02T12:01:00Z', 'main', 1000, 98000, 1000, 1.0)," +
			" ('a3', 's-acme', '2026-12-02T12:02:00Z', 'subagent:Explore', 1000, 49000, 0, 1.0)," +
			" ('a4', 's-acme', '2026-12-02T12:03:00Z', 'main', 1000, 49000, 0, null)",
		// zeta: tokens but no list price: its share is n/a, never 0
		"insert into request (request_id, session, ts_first, query_source, tok_in, tok_cache_read, cost_list_usd) values" +
			" ('z1', 's-zeta', '2026-12-02T12:00:00Z', 'main', 1000, 200000, null)",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func TestLongContextSpendShareMath(t *testing.T) {
	home := longCtxHome(t)
	db, note := openRecord(home)
	if db == nil {
		t.Fatal(note)
	}
	defer db.Close()
	s, err := SpendByWeek(home, db)
	if err != nil {
		t.Fatal(err)
	}
	a := s["2026-W49 acme"]
	if a == nil {
		t.Fatalf("no 2026-W49 acme spend in %v", s)
	}
	if got, ok := a.Share(); !ok || math.Abs(got-60) > 1e-9 || a.USD != 5 || a.AboveUSD != 3 {
		t.Fatalf("acme: want 60%% (3 of 5 $ above 100K), got %+v share %v %v", *a, got, ok)
	}
	z := s["2026-W49 zeta"]
	if z == nil || z.Unpriced != 1 {
		t.Fatalf("zeta: want one unpriced request, got %+v", z)
	}
	if _, ok := z.Share(); ok {
		t.Fatalf("zeta has no priced spend: want no share (n/a), got one")
	}
	out := report(t, home)
	if !regexp.MustCompile(`(?m)^\s*acme .* 60\.0%\*\s*$`).MatchString(out) {
		t.Errorf("acme row lacks its 60.0%%* long-context share (one request unpriced):\n%s", out)
	}
	if !regexp.MustCompile(`(?m)^\s*zeta .* n/a\s*$`).MatchString(out) {
		t.Errorf("zeta row must end in n/a for its long-context share:\n%s", out)
	}
	if !strings.Contains(out, "ctx>100K$: ") {
		t.Errorf("no note on what the ctx>100K$ column counts:\n%s", out)
	}
}

func TestLongContextShareWithNoRecordStoreSaysNA(t *testing.T) {
	_, home := testutil.Temp(t)
	testutil.Write(t, filepath.Join(home, "bus", "acme.log"), "2026-11-30T10:00 DONE acme:builder -> acme:lead — x\n")
	out := report(t, home)
	if !strings.Contains(out, "ctx>100K$: n/a: no record.db") {
		t.Fatalf("want the long-context note to say n/a and why:\n%s", out)
	}
	if regexp.MustCompile(`(?m)^\s*acme .* 0\.0%\s*$`).MatchString(out) {
		t.Fatalf("a missing store must not read as 0%%:\n%s", out)
	}
}
