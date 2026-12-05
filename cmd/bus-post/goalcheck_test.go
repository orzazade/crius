package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orzazade/crius/internal/testutil"
)

// leadHome gives a home whose projects.toml lists <project>:lead with the status file at status, and a bus log.
func leadHome(t *testing.T, project, status string) (log string) {
	home, log := setup(t)
	testutil.Write(t, filepath.Join(home, "projects.toml"),
		"[projects."+project+"]\nleads = { lead = \""+status+"\" }\n")
	return log
}

// copyTestdata copies a testdata file into dir and returns its path.
func copyTestdata(t *testing.T, name, dir string) string {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "STATUS.md")
	testutil.Write(t, p, string(b))
	return p
}

// alertsOf gives the ALERT lines bus-post wrote on the bus for a lead's GOAL block.
func alertsOf(t *testing.T, log string) []string {
	var out []string
	for _, l := range strings.Split(busText(t, log), "\n") {
		if strings.Contains(l, " ALERT crius:bus-post -> ") {
			out = append(out, l)
		}
	}
	return out
}

// wantPostedWithAlert checks the DONE was posted (rc 0, first line) and one ALERT to the lead follows it, holding each of
// want. A DONE records a real completion, so a GOAL block the report cannot read never stops it (crius-judge VERDICT
// cause 3, 12-06): the lead is told instead.
func wantPostedWithAlert(t *testing.T, log, lead string, rc int, errs string, want ...string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(busText(t, log), "\n"), "\n")
	if rc != 0 || !strings.Contains(lines[0], " DONE "+lead+" -> ") {
		t.Fatalf("want the DONE posted (rc 0, first line), got rc %d, bus %q, stderr %s", rc, busText(t, log), errs)
	}
	a := alertsOf(t, log)
	if len(a) != 1 || len(lines) != 2 || !strings.Contains(a[0], " ALERT crius:bus-post -> "+lead+" — ") {
		t.Fatalf("want one ALERT to %s after the DONE, got bus %q", lead, busText(t, log))
	}
	for _, w := range want {
		if !strings.Contains(a[0], w) {
			t.Errorf("ALERT lacks %q:\n%s", w, a[0])
		}
	}
	if !strings.Contains(errs, "ALERT") {
		t.Errorf("stderr does not tell the poster about the ALERT:\n%s", errs)
	}
}

func wantPostedNoAlert(t *testing.T, log string, rc int, errs string) {
	t.Helper()
	if rc != 0 || !strings.Contains(busText(t, log), " DONE ") || len(alertsOf(t, log)) != 0 {
		t.Fatalf("want posted with no ALERT, got rc %d, bus %q, stderr %s", rc, busText(t, log), errs)
	}
}

// The two GOAL blocks Crius nudged by hand on 12-05 (text made neutral, defects kept): one heading had no time, the
// other's done milestones had no refs.
func TestADoneFromALeadWithAnUnreadableGoalIsPostedWithAnAlert(t *testing.T) {
	for _, c := range []struct{ project, file, why, fix string }{
		{"teama", "goal-heading-1205.md", "line 3: heading needs (YYYY-MM-DD HH:MM)", "## GOAL (2026-12-05 23:58)"},
		{"teamb", "goal-refs-1205.md", "line 3: a done milestone needs refs after ·", " · <refs"},
	} {
		t.Run(c.project, func(t *testing.T) {
			status := copyTestdata(t, c.file, t.TempDir())
			log := leadHome(t, c.project, status)
			rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", c.project+":lead", "crius:lead", "M10 done · 71c4164")
			wantPostedWithAlert(t, log, c.project+":lead", rc, errs, c.why, c.fix, "RULES.md §3.1")
			if !strings.Contains(errs, status) {
				t.Errorf("stderr lacks the status file %s:\n%s", status, errs)
			}
		})
	}
}

func TestADoneWithAReadableGoalHasNoAlert(t *testing.T) {
	for _, c := range []struct{ project, file string }{
		{"teama", "goal-heading-1205-fixed.md"}, {"teamb", "goal-refs-1205-fixed.md"},
	} {
		t.Run(c.project, func(t *testing.T) {
			log := leadHome(t, c.project, copyTestdata(t, c.file, t.TempDir()))
			rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", c.project+":lead", "crius:lead", "M10 done")
			wantPostedNoAlert(t, log, rc, errs)
		})
	}
}

// Only a DONE is checked against the GOAL block, and only from a role listed in leads.
func TestOtherLinesAndOtherRolesAreUnchanged(t *testing.T) {
	log := leadHome(t, "teama", copyTestdata(t, "goal-heading-1205.md", t.TempDir()))
	for _, a := range [][]string{
		{"INFO", "teama:lead", "crius:lead", "working on M10"},
		{"DONE", "teama:builder", "teama:lead", "M10 built"},
		{"DONE", "teamb:lead", "crius:lead", "a project with no leads entry"},
	} {
		if rc, errs := post(t, at("2026-12-05T23:58"), append([]string{log}, a...)...); rc != 0 {
			t.Errorf("%v: want posted, got rc %d: %s", a, rc, errs)
		}
	}
	if a := alertsOf(t, log); len(a) != 0 {
		t.Fatalf("want no ALERT, got %q", a)
	}
}

func TestADoneWithNoProjectsFileIsPosted(t *testing.T) {
	_, log := setup(t)
	rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", "teama:lead", "crius:lead", "x")
	wantPostedNoAlert(t, log, rc, errs)
}

// A status file that cannot be read gets its own ALERT, never a silent pass.
func TestADoneWhoseStatusFileIsMissingIsPostedWithAnAlert(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "STATUS.md")
	log := leadHome(t, "teama", missing)
	rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", "teama:lead", "crius:lead", "x")
	wantPostedWithAlert(t, log, "teama:lead", rc, errs, "cannot read the status file")
	if !strings.Contains(errs, missing) {
		t.Errorf("stderr lacks %s:\n%s", missing, errs)
	}
}

func TestADoneWhoseStatusFileHasNoGoalIsPostedWithAnAlert(t *testing.T) {
	status := filepath.Join(t.TempDir(), "STATUS.md")
	testutil.Write(t, status, "# Team A status\n\nall good\n")
	log := leadHome(t, "teama", status)
	rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", "teama:lead", "crius:lead", "x")
	wantPostedWithAlert(t, log, "teama:lead", rc, errs, "no GOAL block")
}

// Review P2: who is a lead is not known, so no ALERT wakes a member that cannot fix projects.toml; the poster is told.
func TestABrokenProjectsFileIsSaidWithNoAlert(t *testing.T) {
	home, log := setup(t)
	testutil.Write(t, filepath.Join(home, "projects.toml"), "[projects.teama\n")
	rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", "teamb:p5", "teamb:lead", "x")
	wantPostedNoAlert(t, log, rc, errs)
	if !strings.Contains(errs, "cannot read projects.toml") {
		t.Errorf("stderr does not say projects.toml cannot be read:\n%s", errs)
	}
}

// A lead whose status file is a git object (crius = { build = "git:…#origin/main:docs/notes/RESUME.md" }) is read from
// that object, as the digest reads it.
func TestADoneFromALeadWithAGitStatusFileIsChecked(t *testing.T) {
	repo := t.TempDir()
	copyTestdata(t, "goal-heading-1205.md", repo)
	for _, a := range [][]string{{"init", "-q"}, {"add", "STATUS.md"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "s"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, a...)...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	log := leadHome(t, "teama", "git:"+repo+"#HEAD:STATUS.md")
	rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", "teama:lead", "crius:lead", "x")
	wantPostedWithAlert(t, log, "teama:lead", rc, errs, "heading needs (YYYY-MM-DD HH:MM)")
	if !strings.Contains(errs, "commit it so HEAD holds the fix") {
		t.Errorf("stderr lacks the git fix:\n%s", errs)
	}
}

// Review P1: a GIT_DIR from the caller (a hook, a wrapper) would win over git -C and read another repo's object, so a
// GOAL block the digest reads fine would be alerted on.
func TestAGitLeadIsReadFromItsOwnRepoWhateverGitDirSays(t *testing.T) {
	repo, other := t.TempDir(), t.TempDir()
	copyTestdata(t, "goal-heading-1205-fixed.md", repo)
	for _, a := range [][]string{{"-C", repo, "init", "-q"}, {"-C", repo, "add", "STATUS.md"},
		{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "s"}, {"-C", other, "init", "-q"}} {
		if out, err := exec.Command("git", a...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	log := leadHome(t, "teama", "git:"+repo+"#HEAD:STATUS.md")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", "teama:lead", "crius:lead", "x")
	wantPostedNoAlert(t, log, rc, errs)
}
