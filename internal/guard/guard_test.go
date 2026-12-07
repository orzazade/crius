package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSettings(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The rules are the Bash entries of permissions.ask in the settings files, minus the production ones (Crius refuses
// those with its own hook): one source, so a new ask entry is guarded with no code change.
func TestLoadRulesTakesBashAsksWithoutProd(t *testing.T) {
	d := t.TempDir()
	a := writeSettings(t, d, `{"permissions":{"ask":["Bash(git push --force*)","Bash(kubectl *prod*)","Read(/x)",
		"Bash(az * delete*)","Bash(git branch -D *)"],"deny":["Bash(rm -rf /)"]}}`)
	b := filepath.Join(d, "other.json")
	if err := os.WriteFile(b, []byte(`{"permissions":{"ask":["Bash(git push --force*)","Bash(helm uninstall *)","Bash(psql *PROD*)"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rules, err := LoadRules([]string{a, b, filepath.Join(d, "missing.json")})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rules {
		got = append(got, r.Pattern)
	}
	want := "git push --force*|az * delete*|git branch -D *|helm uninstall *"
	if strings.Join(got, "|") != want {
		t.Fatalf("rules = %q, want %q", strings.Join(got, "|"), want)
	}
}

// A settings file that exists but cannot be read is an error, never "no rules" (that would let everything through).
func TestLoadRulesUnreadableFileIsAnError(t *testing.T) {
	p := writeSettings(t, t.TempDir(), `{"permissions":`)
	if _, err := LoadRules([]string{p}); err == nil {
		t.Fatal("broken settings.json gave no error")
	}
}

func TestMatch(t *testing.T) {
	rules := []Rule{{Pattern: "git push --force*"}, {Pattern: "git push * -f"}, {Pattern: "git branch -D *"},
		{Pattern: "kubectl * delete *"}, {Pattern: "docker volume rm *"}, {Pattern: "git reset --hard*"},
		{Pattern: "echo probe:*"}}
	for _, c := range []struct {
		cmd  string
		hit  string
		note string
	}{
		{"git push --force origin x", "git push --force*", "plain"},
		{"git push origin x -f", "git push * -f", "flag at the end"},
		{"git status && git branch -D old", "git branch -D *", "second command of a list"},
		{"cd /x; git reset --hard HEAD~1", "git reset --hard*", "after ;"},
		{"git -C /some/repo branch -D old", "git branch -D *", "git -C is skipped"},
		{"git -c user.name=x -C /r push --force", "git push --force*", "git -c and -C are skipped"},
		{"FOO=1 sudo git push --force", "git push --force*", "assignment and sudo"},
		{"bash -c 'git branch -D x'", "git branch -D *", "inside bash -c"},
		{"echo $(git branch -D x)", "git branch -D *", "inside a command substitution"},
		{"( git reset --hard )", "git reset --hard*", "in a subshell"},
		{`git branch "-D" x`, "git branch -D *", "quoted word"},
		{"kubectl --context dev delete pod x", "kubectl * delete *", "middle glob"},
		{"echo probe:hello", "echo probe:*", "legacy :* prefix form"},
		{"git branch -d old", "", "lower-case -d is not -D"},
		{"git push origin x", "", "no force"},
		{"echo 'git push --force'", "", "text, not a command"},
		{"git log --grep 'git reset --hard'", "", "text in an argument"},
	} {
		r, ok, err := Match(rules, c.cmd)
		if err != nil {
			t.Fatalf("%s: %v", c.note, err)
		}
		if got := map[bool]string{true: r.Pattern, false: ""}[ok]; got != c.hit {
			t.Errorf("%s: Match(%q) = %q, want %q", c.note, c.cmd, got, c.hit)
		}
	}
}

// A command the bash parser cannot read is matched on its raw text: a refusal by mistake is better than a force push
// let through.
func TestMatchUnparsableFallsBackToRawText(t *testing.T) {
	r, ok, err := Match([]Rule{{Pattern: "git push --force*"}}, "git push --force $(( ")
	if err != nil || !ok || r.Pattern != "git push --force*" {
		t.Fatalf("got %v %v %v", r, ok, err)
	}
}

func store(t *testing.T) Store { return Store{Dir: filepath.Join(t.TempDir(), "guard")} }

var t0 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)

// No allow: Consume says no.
func TestConsumeWithoutAllowRefuses(t *testing.T) {
	s := store(t)
	ok, err := s.Consume("sess-1", "git push --force", t0)
	if err != nil || ok {
		t.Fatalf("Consume = %v, %v; want false, nil", ok, err)
	}
}

// The owner's yes lets that exact command through once, in that session only.
func TestAllowWorksOnceForTheExactCommandAndSession(t *testing.T) {
	s := store(t)
	a, fresh, err := s.Ask(Ask{Session: "sess-1", Command: "git push --force", Host: "mac", Cwd: "/r", Rule: "git push --force*"}, t0)
	if err != nil || !fresh || !strings.HasPrefix(a.ID, "g") {
		t.Fatalf("Ask = %+v %v %v", a, fresh, err)
	}
	if _, err := s.Allow(a.ID, "mac", 15*time.Minute, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ sess, cmd string }{{"sess-2", "git push --force"}, {"sess-1", "git push --force "}, {"sess-1", "git push --force x"}} {
		if ok, err := s.Consume(c.sess, c.cmd, t0.Add(2*time.Minute)); err != nil || ok {
			t.Fatalf("Consume(%q, %q) = %v, %v; want false (other session or command)", c.sess, c.cmd, ok, err)
		}
	}
	if ok, err := s.Consume("sess-1", "git push --force", t0.Add(2*time.Minute)); err != nil || !ok {
		t.Fatalf("first Consume = %v, %v; want true", ok, err)
	}
	if ok, err := s.Consume("sess-1", "git push --force", t0.Add(3*time.Minute)); err != nil || ok {
		t.Fatalf("second Consume = %v, %v; want false (used once)", ok, err)
	}
}

func TestAllowExpires(t *testing.T) {
	s := store(t)
	a, _, err := s.Ask(Ask{Session: "s", Command: "git branch -D x", Host: "mac"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Allow(a.ID, "mac", 15*time.Minute, t0); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Consume("s", "git branch -D x", t0.Add(16*time.Minute)); err != nil || ok {
		t.Fatalf("Consume after expiry = %v, %v; want false", ok, err)
	}
	if ok, _ := s.Consume("s", "git branch -D x", t0.Add(time.Minute)); ok {
		t.Fatal("an expired allow was kept and used later")
	}
}

// The same refused command asks once: a session that retries does not flood the owner's inbox.
func TestAskOnceWhilePending(t *testing.T) {
	s := store(t)
	in := Ask{Session: "s", Command: "git branch -D x", Host: "mac"}
	a, fresh, err := s.Ask(in, t0)
	if err != nil || !fresh {
		t.Fatal(fresh, err)
	}
	b, fresh, err := s.Ask(in, t0.Add(time.Hour))
	if err != nil || fresh || b.ID != a.ID {
		t.Fatalf("second Ask: fresh=%v id=%s want %s, %v", fresh, b.ID, a.ID, err)
	}
	if _, fresh, _ = s.Ask(in, t0.Add(25*time.Hour)); !fresh {
		t.Fatal("an ask a day old is not asked again")
	}
}

// An allow is written on the machine whose hook will read it: a yes for a Legion command written on the Mac would
// never be found there, so it is refused loudly.
func TestAllowOnOtherHostRefused(t *testing.T) {
	s := store(t)
	a, _, _ := s.Ask(Ask{Session: "s", Command: "git branch -D x", Host: "legion"}, t0)
	if _, err := s.Allow(a.ID, "mac", 15*time.Minute, t0); err == nil || !strings.Contains(err.Error(), "legion") {
		t.Fatalf("Allow on another host: %v", err)
	}
	if _, err := s.Allow("g0000000000000000", "mac", time.Minute, t0); err == nil {
		t.Fatal("Allow of an unknown ask gave no error")
	}
}

func TestTagFinds(t *testing.T) {
	if id, ok := Tag("[guard g0123456789abcdef] Allow once? ..."); !ok || id != "g0123456789abcdef" {
		t.Fatalf("Tag = %q %v", id, ok)
	}
	if _, ok := Tag("no tag here"); ok {
		t.Fatal("Tag found one in plain text")
	}
}
