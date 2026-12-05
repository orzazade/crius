package quota

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Playbook 11-24 06:00: crius (persona personal) has a folder only on max1; max3 has only a work folder. When max1 is at
// its limit, max3 takes the session in its work folder rather than none (owner 12-05: the accounts are equal, so the
// persona's own folder goes first only while one of them has room).
func TestPickTakesAnotherPersonasFolderWhenItsOwnAreFull(t *testing.T) {
	root := t.TempDir()
	work, personal := filepath.Join(root, ".claude-work", "projects"), filepath.Join(root, ".claude", "projects")
	for _, d := range []string{work, personal} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	folder := func(name, id, persona string) string {
		d := filepath.Join(root, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, ".claude.json"), []byte(`{"oauthAccount":{"accountUuid":"`+id+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if p := filepath.Join(d, "projects"); p != persona {
			if err := os.Symlink(persona, p); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
	own, wm := folder(".claude", "acct-1", personal), folder(".claude-work-max", "acct-1", work)
	m3, ent := folder(".claude-work-max3", "acct-3", work), folder(".claude-work", "acct-ent", work)
	l1, _ := LoginOf(wm)
	l3, _ := LoginOf(m3)
	le, _ := LoginOf(ent)
	as := &Accounts{Rows: []Acct{
		{Name: "ent", Plan: "enterprise", Login: le, Dirs: []string{ent}}, // never picked (owner 11-07), even with room
		{Name: "max1", Plan: "max", Login: l1, Dirs: []string{own, wm}},
		{Name: "max3", Plan: "max", Login: l3, Dirs: []string{m3}},
	}}
	now := time.Now()
	use := func(login string, seven float64, in time.Duration) AcctUse {
		return AcctUse{Login: login, SevenPct: seven, FivePct: 10, SevenAt: now.Add(-time.Minute),
			FiveAt: now.Add(-time.Minute), Reset: now.Add(in), FiveReset: now.Add(time.Hour), FiveKnown: true}
	}
	r := func(one, three float64) *Report {
		return &Report{Now: now, Accounts: []AcctUse{use(le, 1, time.Minute), use(l1, one, time.Hour), use(l3, three, 72*time.Hour)}}
	}
	name, dir, why, err := Pick(r(96, 44), as, personal, "max", 0)
	if err != nil || name != "max3" || dir != m3 {
		t.Fatalf("personal, only max1 has a folder here and it is full, max3 7d 44%%: picked %q %q (%s), err %v; want max3 %s", name, dir, why, err, m3)
	}
	if w := "no Max account has a folder under " + personal + " with room"; !strings.Contains(why, w) {
		t.Errorf("why %q lacks %q", why, w)
	}
	// max1 has room: the persona's own folder, though max3 has more room.
	if name, dir, _, err := Pick(r(10, 44), as, personal, "max", 0); err != nil || name != "max1" || dir != own {
		t.Errorf("max1 has room: picked %q %q, err %v; want max1 %s", name, dir, err, own)
	}
	// Review 12-05: max1's week unknown, max3 measured with room: max3 in its work folder, as an unknown row is picked only
	// when no measured row has room.
	if name, dir, why, err := Pick(&Report{Now: now, Accounts: []AcctUse{use(l3, 44, 72*time.Hour)}}, as, personal, "max", 0); err != nil ||
		name != "max3" || dir != m3 || strings.Contains(why, PickedBlind) {
		t.Errorf("max1 unknown, max3 44%%: picked %q %q (%s), err %v; want max3 %s", name, dir, why, err, m3)
	}
	// Both full: refused, never the enterprise row.
	if name, _, _, err := Pick(r(96, 97), as, personal, "max", 0); err == nil || name != "" || !strings.Contains(err.Error(), "at its limit") {
		t.Errorf("both full: picked %q, err %v; want at its limit", name, err)
	}
	// A project whose persona has no folder anywhere is still not placed (launch.Run refuses it).
	if name, dir, _, err := Pick(r(10, 44), as, filepath.Join(root, "none", "projects"), "max", 0); name != "" || dir != "" || err != nil {
		t.Errorf("no folder here: %q %q %v", name, dir, err)
	}
	// Review 11-24: max3 lists a personal folder whose .claude.json cannot be read, and its good work folder first. The
	// read error must come back as it is; it is not "no folder had room", so no quiet move to the work folder.
	bad := filepath.Join(root, ".claude-max3-personal")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, ".claude.json"), []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(personal, filepath.Join(bad, "projects")); err != nil {
		t.Fatal(err)
	}
	broken := &Accounts{Rows: []Acct{as.Rows[0], as.Rows[1], {Name: "max3", Plan: "max", Login: l3, Dirs: []string{m3, bad}}}}
	name, dir, why, err = Pick(r(10, 44), broken, personal, "max", 0)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(bad, ".claude.json")) || name != "" || dir != "" {
		t.Errorf("broken personal folder on max3: picked %q %q (%s), err %v; want the read error of %s", name, dir, why, err, bad)
	}
}
