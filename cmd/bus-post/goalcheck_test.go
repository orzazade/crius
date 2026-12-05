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

// The two GOAL blocks Crius nudged by hand on 12-05 (text made neutral, defects kept): one heading had no time, the other's done milestones had no refs.
func TestADoneFromALeadWithAnUnreadableGoalIsRefused(t *testing.T) {
	for _, c := range []struct{ project, file, why, fix string }{
		{"teama", "goal-heading-1205.md", "line 3: heading needs (YYYY-MM-DD HH:MM)", "## GOAL (2026-12-05 23:58)"},
		{"teamb", "goal-refs-1205.md", "line 3: a done milestone needs refs after ·", " · <refs"},
	} {
		t.Run(c.project, func(t *testing.T) {
			status := copyTestdata(t, c.file, t.TempDir())
			log := leadHome(t, c.project, status)
			rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", c.project+":lead", "crius:lead", "M10 done · 71c4164")
			if rc != 2 || busText(t, log) != "" {
				t.Fatalf("want refused (rc 2, nothing posted), got rc %d, bus %q, stderr %s", rc, busText(t, log), errs)
			}
			for _, want := range []string{status, c.why, c.fix, "RULES.md §3.1"} {
				if !strings.Contains(errs, want) {
					t.Errorf("stderr lacks %q:\n%s", want, errs)
				}
			}
		})
	}
}

func TestADoneIsPostedOnceTheGoalIsFixed(t *testing.T) {
	for _, c := range []struct{ project, file string }{
		{"teama", "goal-heading-1205-fixed.md"}, {"teamb", "goal-refs-1205-fixed.md"},
	} {
		t.Run(c.project, func(t *testing.T) {
			log := leadHome(t, c.project, copyTestdata(t, c.file, t.TempDir()))
			rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", c.project+":lead", "crius:lead", "M10 done")
			if rc != 0 || !strings.Contains(busText(t, log), "DONE "+c.project+":lead -> crius:lead") {
				t.Fatalf("want posted, got rc %d, bus %q, stderr %s", rc, busText(t, log), errs)
			}
		})
	}
}

// Only a DONE is held to the GOAL block, and only from a role listed in leads.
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
}

func TestADoneWithNoProjectsFileIsPosted(t *testing.T) {
	_, log := setup(t)
	if rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", "teama:lead", "crius:lead", "x"); rc != 0 {
		t.Fatal(rc, errs)
	}
}

// A status file that cannot be read is its own refusal, never a silent pass.
func TestADoneWhoseStatusFileIsMissingIsRefused(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "STATUS.md")
	log := leadHome(t, "teama", missing)
	rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", "teama:lead", "crius:lead", "x")
	if rc != 2 || busText(t, log) != "" || !strings.Contains(errs, "cannot read the status file") ||
		!strings.Contains(errs, missing) {
		t.Fatalf("rc %d bus %q stderr %s", rc, busText(t, log), errs)
	}
}

func TestADoneWhoseStatusFileHasNoGoalIsRefused(t *testing.T) {
	dir := t.TempDir()
	status := filepath.Join(dir, "STATUS.md")
	testutil.Write(t, status, "# Team A status\n\nall good\n")
	log := leadHome(t, "teama", status)
	rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", "teama:lead", "crius:lead", "x")
	if rc != 2 || busText(t, log) != "" || !strings.Contains(errs, "no GOAL block") {
		t.Fatalf("rc %d bus %q stderr %s", rc, busText(t, log), errs)
	}
}

func TestABrokenProjectsFileIsRefused(t *testing.T) {
	home, log := setup(t)
	testutil.Write(t, filepath.Join(home, "projects.toml"), "[projects.teama\n")
	rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", "teama:lead", "crius:lead", "x")
	if rc != 2 || busText(t, log) != "" || !strings.Contains(errs, "projects.toml") {
		t.Fatalf("rc %d bus %q stderr %s", rc, busText(t, log), errs)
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
	if rc != 2 || busText(t, log) != "" || !strings.Contains(errs, "heading needs (YYYY-MM-DD HH:MM)") ||
		!strings.Contains(errs, "commit it so HEAD holds the fix") {
		t.Fatalf("rc %d bus %q stderr %s", rc, busText(t, log), errs)
	}
}

// Review P1: a GIT_DIR from the caller (a hook, a wrapper) would win over git -C and read another repo's object, so a
// GOAL block the digest reads fine would be refused.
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
	if rc, errs := post(t, at("2026-12-05T23:58"), log, "DONE", "teama:lead", "crius:lead", "x"); rc != 0 {
		t.Fatalf("want posted, got rc %d: %s", rc, errs)
	}
}
