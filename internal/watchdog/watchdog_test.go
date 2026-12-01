package watchdog

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/store"
	"github.com/orzazade/crius/internal/testutil"
)

type wc struct {
	t            *testing.T
	home, tx, hb string
	now          time.Time
}

func newWC(t *testing.T) *wc {
	root, home := testutil.Temp(t)
	for _, d := range []string{"bus", "state"} {
		os.MkdirAll(filepath.Join(home, d), 0o700)
	}
	txRoot := filepath.Join(root, "projects")
	testutil.Write(t, filepath.Join(home, "projects.toml"), "[transcripts]\npersonal = \""+txRoot+"\"\n")
	w := &wc{t: t, home: home, tx: filepath.Join(txRoot, "-x", "s.jsonl"), hb: filepath.Join(home, "heartbeat"),
		now: time.Now().Truncate(time.Second)}
	testutil.Write(t, w.tx, "{}\n")
	testutil.Write(t, w.hb, "x")
	return w
}

func (w *wc) age(path string, ago time.Duration) {
	ts := w.now.Add(-ago)
	if err := os.Chtimes(path, ts, ts); err != nil {
		w.t.Fatal(err)
	}
}

func (w *wc) watch(now, wake time.Time) []string {
	w.t.Helper()
	if err := Check(w.home, now, wake, 20*time.Minute); err != nil {
		w.t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(w.home, "bus", "crius.log"))
	if os.IsNotExist(err) {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestStaleHeartbeatWithGrowingTranscriptsAlertsOnce(t *testing.T) {
	w := newWC(t)
	w.age(w.hb, 21*time.Minute)
	w.age(w.tx, time.Minute)
	got := w.watch(w.now, time.Time{})
	if len(got) != 1 || !regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d ALERT crius:watchdog -> crius — ingest heartbeat 21 min old`).MatchString(got[0]) {
		t.Fatal(got)
	}
	if got := w.watch(w.now, time.Time{}); len(got) != 1 {
		t.Fatal(got)
	}
}

func TestFreshHeartbeatOrQuietTranscriptsDoNotAlert(t *testing.T) {
	w := newWC(t)
	w.age(w.hb, 10*time.Minute)
	w.age(w.tx, time.Minute)
	if got := w.watch(w.now, time.Time{}); got != nil {
		t.Fatal(got)
	}
	w.age(w.hb, time.Hour)
	w.age(w.tx, 2*time.Hour)
	if got := w.watch(w.now, time.Time{}); got != nil {
		t.Fatal(got)
	}
}

func TestRecentWakeFromSleepDoesNotAlert(t *testing.T) {
	w := newWC(t)
	w.age(w.hb, 8*time.Hour)
	w.age(w.tx, time.Minute)
	if got := w.watch(w.now, w.now.Add(-5*time.Minute)); got != nil {
		t.Fatal(got)
	}
}

func TestMissingHeartbeatAlerts(t *testing.T) {
	w := newWC(t)
	os.Remove(w.hb)
	w.age(w.tx, time.Minute)
	got := w.watch(w.now, time.Time{})
	if len(got) != 1 || !strings.Contains(got[0], "no ingest heartbeat") {
		t.Fatal(got)
	}
}

// Codex P2 on the Python version: the watchdog watched fixed folders, not the ones the ingest reads.
func TestTheWatchdogReadsTheTranscriptRootsFromProjectsToml(t *testing.T) {
	w := newWC(t)
	other := filepath.Join(filepath.Dir(w.home), "other-root")
	testutil.Write(t, filepath.Join(w.home, "projects.toml"), "[transcripts]\nwork = \""+other+"\"\n")
	tx := filepath.Join(other, "-y", "s.jsonl")
	testutil.Write(t, tx, "{}\n")
	w.age(w.hb, time.Hour)
	w.age(w.tx, 2*time.Hour)
	w.age(tx, time.Minute)
	if got := w.watch(w.now, time.Time{}); len(got) != 1 {
		t.Fatal(got)
	}
}

func TestNoTranscriptRootIsAnError(t *testing.T) {
	w := newWC(t)
	testutil.Write(t, filepath.Join(w.home, "projects.toml"), "[transcripts]\nwork = \"/nonexistent/crius-test\"\n")
	if err := Check(w.home, w.now, time.Time{}, 20*time.Minute); err == nil {
		t.Fatal("no error")
	}
}

// Design §9 step 2: stop the ingest -> alert in <= 30 min. The ingest stamps at t0 and stops; the watchdog runs
// every 5 min (launchd); sessions keep writing.
func TestAStoppedIngestIsFlaggedWithin30Minutes(t *testing.T) {
	w := newWC(t)
	t0 := w.now.Add(-time.Hour)
	w.age(w.hb, time.Hour)
	var first time.Duration
	for step := 1; step <= 12; step++ {
		at := t0.Add(time.Duration(step) * 5 * time.Minute)
		ts := at.Add(-30 * time.Second)
		os.Chtimes(w.tx, ts, ts)
		if got := w.watch(at, time.Time{}); got != nil && first == 0 {
			first = at.Sub(t0)
		}
	}
	if first == 0 || first > 30*time.Minute {
		t.Fatal(first)
	}
}

// Codex P1 on the Go version: a root that could not be read was dropped, so the watchdog stayed quiet.
func TestAnUnreadableRootIsAnError(t *testing.T) {
	w := newWC(t)
	locked := filepath.Join(filepath.Dir(w.home), "locked")
	os.MkdirAll(filepath.Join(locked, "projects"), 0o700)
	os.Chmod(locked, 0)
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	testutil.Write(t, filepath.Join(w.home, "projects.toml"), "[transcripts]\npersonal = \""+filepath.Dir(filepath.Dir(w.tx))+
		"\"\nwork = \""+filepath.Join(locked, "projects")+"\"\n")
	w.age(w.hb, time.Hour)
	w.age(w.tx, 2*time.Hour)
	if err := Check(w.home, w.now, time.Time{}, 20*time.Minute); err == nil {
		t.Fatal("no error")
	}
}

// Codex P2 on the Go version: after the clock moved back, a heartbeat or wake time in the future read as fresh.
func TestAFutureHeartbeatOrWakeIsAnError(t *testing.T) {
	w := newWC(t)
	w.age(w.hb, -2*time.Hour)
	if err := Check(w.home, w.now, time.Time{}, 20*time.Minute); err == nil {
		t.Fatal("future heartbeat: no error")
	}
	w.age(w.hb, time.Minute)
	if err := Check(w.home, w.now, w.now.Add(2*time.Hour), 20*time.Minute); err == nil {
		t.Fatal("future wake: no error")
	}
}

// Codex P2 on the Go version: a root that is a symlink was accepted but never walked.
func TestASymlinkedRootIsWalked(t *testing.T) {
	w := newWC(t)
	link := filepath.Join(filepath.Dir(w.home), "link")
	if err := os.Symlink(filepath.Dir(filepath.Dir(w.tx)), link); err != nil {
		t.Fatal(err)
	}
	testutil.Write(t, filepath.Join(w.home, "projects.toml"), "[transcripts]\npersonal = \""+link+"\"\n")
	w.age(w.hb, time.Hour)
	w.age(w.tx, time.Minute)
	if got := w.watch(w.now, time.Time{}); len(got) != 1 {
		t.Fatal(got)
	}
}

// Codex P2 on the Go version: with no heartbeat, activity during the wake grace fell out of the moving window.
func TestAMissingHeartbeatStillAlertsAfterTheWakeGrace(t *testing.T) {
	w := newWC(t)
	os.Remove(w.hb)
	w.age(w.tx, 26*time.Minute)
	if got := w.watch(w.now, w.now.Add(-30*time.Minute)); len(got) != 1 {
		t.Fatal(got)
	}
}

// Codex P2 on the Go version: after a recovery, a second missing heartbeat did not alert again.
func TestAFreshHeartbeatRearmsTheMissingAlert(t *testing.T) {
	w := newWC(t)
	os.Remove(w.hb)
	w.age(w.tx, time.Minute)
	w.watch(w.now, time.Time{})
	testutil.Write(t, w.hb, "x")
	w.age(w.hb, time.Minute)
	w.watch(w.now, time.Time{})
	os.Remove(w.hb)
	if got := w.watch(w.now, time.Time{}); len(got) != 2 {
		t.Fatal(got)
	}
}

// A bus that ends mid-line (a writer that died) must not swallow the alert into that line.
func TestAnAlertAfterAPartialLineStartsOnItsOwnLine(t *testing.T) {
	_, home := testutil.Temp(t)
	log := filepath.Join(home, "bus", "crius.log")
	testutil.Write(t, log, "2026-10-21T22:00 INFO quotes:lead -> crius:lead — half a li")
	if err := Post(home, time.Date(2026, 10, 21, 22, 5, 0, 0, time.Local), "wakewatch cannot reach the owner"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if !regexp.MustCompile(`(?m)^2026-10-21T22:05 ALERT crius:watchdog -> crius — wakewatch cannot reach the owner\n\z`).Match(b) ||
		!strings.Contains(string(b), "half a li\n") {
		t.Fatalf("%q", b)
	}
}

// Bus 11-08 02:44: every ingest run from 10-30 to 11-08 was partial, so the heartbeat stayed stale for 9 days, and the
// watchdog alerted once on its stamp and never again. While it stays stale the alert repeats every 6 h, with its age.
func TestAStaleStreakAlertsAgainEverySixHours(t *testing.T) {
	w := newWC(t)
	w.age(w.hb, 21*time.Minute)
	w.age(w.tx, time.Minute)
	if got := w.watch(w.now, time.Time{}); len(got) != 1 {
		t.Fatal(got)
	}
	if got := w.watch(w.now.Add(6*time.Hour-time.Minute), time.Time{}); len(got) != 1 {
		t.Fatalf("repeated before 6 h: %q", got)
	}
	got := w.watch(w.now.Add(6*time.Hour), time.Time{})
	if len(got) != 2 || !strings.Contains(got[1], "ingest heartbeat 381 min old") || !strings.Contains(got[1], "repeats every 6 h") {
		t.Fatalf("no repeat at 6 h: %q", got)
	}
	if got := w.watch(w.now.Add(9*time.Hour), time.Time{}); len(got) != 2 {
		t.Fatalf("repeated again within 6 h of the last alert: %q", got)
	}
	// the clock moved back after the last alert: its mark lies in the future, and the alert is due, not held 6 h more
	if got := w.watch(w.now.Add(5*time.Hour), time.Time{}); len(got) != 3 {
		t.Fatalf("a mark in the future held the alert: %q", got)
	}
}

// 12-01: runs stayed partial on a git warning while the line showed unknown types, and the reader guessed wrong. The
// alert names the last run's own reasons, so nobody has to guess from ingest.log.
func TestAStaleHeartbeatAlertSaysWhyTheLastRunWasPartial(t *testing.T) {
	w := newWC(t)
	w.age(w.hb, 40*time.Minute)
	w.age(w.tx, time.Minute)
	db, err := store.Open(w.home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("insert into source_run (started, finished, status, stats) values (?,?,?,?)", "2026-12-01T07:45:00Z",
		"2026-12-01T07:45:09Z", "partial", `{"Status":"partial","Warnings":["3 requests have a model with no list price",`+
			`"git ~/Projects/scifi/axon: branches diverged"],"PartialBecause":["git ~/Projects/scifi/axon: branches diverged"],`+
			`"UnknownTypes":{"data-flow-records":74}}`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	got := w.watch(w.now, time.Time{})
	want := "last ingest run is partial (2026-12-01T07:45:09Z) because: git ~/Projects/scifi/axon: branches diverged"
	if len(got) != 1 || !strings.Contains(got[0], want) || strings.Contains(got[0], "data-flow-records") ||
		strings.Contains(got[0], "list price") {
		t.Fatalf("want the alert to hold %q only as the reason, got %q", want, got)
	}
}

// With no record store yet the alert says no run is recorded, and the watchdog does not create one.
func TestAStaleHeartbeatAlertWithNoStoreSaysNoRunIsRecorded(t *testing.T) {
	w := newWC(t)
	w.age(w.hb, 40*time.Minute)
	w.age(w.tx, time.Minute)
	got := w.watch(w.now, time.Time{})
	if len(got) != 1 || !strings.Contains(got[0], "; no ingest run recorded") {
		t.Fatal(got)
	}
	if _, err := os.Stat(filepath.Join(w.home, "state", "record.db")); !os.IsNotExist(err) {
		t.Fatalf("the watchdog made a record store: %v", err)
	}
}
