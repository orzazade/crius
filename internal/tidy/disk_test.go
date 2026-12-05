package tidy

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

// rustTarget makes dir as cargo leaves a build folder (CACHEDIR.TAG, .rustc_info.json, debug/.fingerprint/x) with every
// time set to age ago.
func rustTarget(t *testing.T, dir string, age time.Duration) {
	t.Helper()
	for _, f := range []string{"CACHEDIR.TAG", ".rustc_info.json", "debug/.fingerprint/x/dep"} {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, 100), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	age2(t, dir, age)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestRustTargetsRemovesOnlyIdleBuildFolders(t *testing.T) {
	root := t.TempDir()
	idle := filepath.Join(root, "a", "rust", "target")
	fresh := filepath.Join(root, "b", "target")
	open := filepath.Join(root, "c", "target")
	named := filepath.Join(root, "d", "target") // a folder called target that cargo did not make
	custom := filepath.Join(root, "e", "build-out")
	rustTarget(t, idle, 96*time.Hour)
	rustTarget(t, fresh, 96*time.Hour)
	rustTarget(t, open, 96*time.Hour)
	rustTarget(t, custom, 96*time.Hour)
	// one build in the last day touches only a deep file: the folder still counts as in use
	deep := filepath.Join(fresh, "debug", ".fingerprint", "x", "dep")
	now := scratchNow.Add(-2 * time.Hour)
	os.Chtimes(deep, now, now)
	os.MkdirAll(named, 0o700)
	os.WriteFile(filepath.Join(named, "keep"), nil, 0o600)
	age2(t, named, 96*time.Hour)

	r, err := RustTargets([]string{root}, scratchNow, 72*time.Hour, []string{filepath.Join(open, "debug", "x.lock")}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Removed, []string{idle, custom}) {
		t.Fatalf("removed %v, want %v and %v", r.Removed, idle, custom)
	}
	if exists(idle) || exists(custom) || !exists(fresh) || !exists(open) || !exists(named) {
		t.Fatalf("idle %v custom %v fresh %v open %v named %v", exists(idle), exists(custom), exists(fresh), exists(open), exists(named))
	}
	if len(r.Held) != 1 || r.Held[0].Path != open || r.Kept != 1 {
		t.Fatalf("held %v kept %d", r.Held, r.Kept)
	}
}

func TestRustTargetsDryRunRemovesNothing(t *testing.T) {
	root := t.TempDir()
	idle := filepath.Join(root, "a", "target")
	rustTarget(t, idle, 96*time.Hour)
	r, err := RustTargets([]string{root}, scratchNow, 72*time.Hour, nil, true)
	if err != nil || len(r.Removed) != 1 || !exists(idle) {
		t.Fatalf("err %v removed %v exists %v", err, r.Removed, exists(idle))
	}
}

func TestRustTargetsMissingRootIsAnError(t *testing.T) {
	if _, err := RustTargets([]string{filepath.Join(t.TempDir(), "gone")}, scratchNow, 72*time.Hour, nil, true); err == nil {
		t.Fatal("a root that cannot be read must fail loudly, not report zero folders")
	}
}

func TestStaleRemovesOldEntriesOnly(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, "marketplace-backup-AAAA")
	newer := filepath.Join(root, "marketplace-backup-BBBB")
	touchedInside := filepath.Join(root, "marketplace-backup-CCCC")
	other := filepath.Join(root, "claude-plugins-official")
	for _, d := range []string{old, newer, touchedInside, other} {
		os.MkdirAll(d, 0o700)
		os.WriteFile(filepath.Join(d, "f"), make([]byte, 10), 0o600)
	}
	age2(t, old, 5*24*time.Hour)
	age2(t, newer, time.Hour)
	age2(t, touchedInside, 5*24*time.Hour)
	recent := scratchNow.Add(-time.Hour)
	os.Chtimes(filepath.Join(touchedInside, "f"), recent, recent)
	age2(t, other, 30*24*time.Hour)

	r, err := Stale(filepath.Join(root, "marketplace-backup-*"), scratchNow, 72*time.Hour, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Removed, []string{old}) || exists(old) || !exists(newer) || !exists(touchedInside) || !exists(other) {
		t.Fatalf("removed %v", r.Removed)
	}
}

func TestStaleHoldsOpenEntries(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "abc")
	os.MkdirAll(db, 0o700)
	os.WriteFile(filepath.Join(db, "context.db"), nil, 0o600)
	age2(t, db, 40*24*time.Hour)
	r, err := Stale(filepath.Join(root, "*"), scratchNow, 30*24*time.Hour, []string{filepath.Join(db, "context.db")}, false)
	if err != nil || len(r.Removed) != 0 || len(r.Held) != 1 || !exists(db) {
		t.Fatalf("err %v removed %v held %v", err, r.Removed, r.Held)
	}
}

func TestOldBinariesKeepsNewestPerTool(t *testing.T) {
	dir := t.TempDir()
	files := map[string]time.Duration{
		"crius-rec": 0, "crius-rec.prev": 1 * time.Hour, "crius-rec.prev-a": 2 * time.Hour, "crius-rec.prev-b": 3 * time.Hour,
		"bus-post": 0, "bus-post.prev-x": 5 * time.Hour,
		"wait-sweep.sh.prev": 1 * time.Hour, "wait-sweep.sh.prev-old": 9 * time.Hour, "wait-sweep.sh.prev-older": 10 * time.Hour,
	}
	for f, age := range files {
		p := filepath.Join(dir, f)
		os.WriteFile(p, make([]byte, 10), 0o700)
		at := scratchNow.Add(-age)
		os.Chtimes(p, at, at)
	}
	r, err := OldBinaries(dir, 2, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(dir, "crius-rec.prev-b"), filepath.Join(dir, "wait-sweep.sh.prev-older")}
	if !slices.Equal(r.Removed, want) {
		t.Fatalf("removed %v, want %v", r.Removed, want)
	}
	for f := range files {
		gone := slices.Contains(want, filepath.Join(dir, f))
		if exists(filepath.Join(dir, f)) == gone {
			t.Fatalf("%s: exists %v, should be gone %v", f, !gone, gone)
		}
	}
}

func TestUnusedImages(t *testing.T) {
	inspect := []byte(`sha256:aaa 2026-10-01 10:00:00.1 +0000 UTC ["rust:1.94"]
sha256:bbb 2026-11-29 10:00:00.1 +0000 UTC ["node:22"]
sha256:ccc 2026-09-01 10:00:00 +0000 UTC ["postgres:16","postgres:latest"]
sha256:ddd 0001-01-01 00:00:00 +0000 UTC ["built:local"]
sha256:eee 2026-08-01 10:00:00 +0000 UTC []
`)
	got, err := UnusedImages(inspect, []string{"sha256:ccc"}, scratchNow, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// aaa: old and unused. bbb: pulled 1 day ago. ccc: a container uses it. ddd: no tag time, keep. eee: no tag.
	if !slices.Equal(got, []string{"rust:1.94"}) {
		t.Fatalf("got %v", got)
	}
	if _, err := UnusedImages([]byte("garbage line\n"), nil, scratchNow, time.Hour); err == nil {
		t.Fatal("a line it cannot read must be an error")
	}
}

func TestRustTargetsHoldsBusyLocksWorkAndSkipsOtherCaches(t *testing.T) {
	root := t.TempDir()
	busy := filepath.Join(root, "busy", "target")
	work := filepath.Join(root, "work", "target")
	pipCache := filepath.Join(root, "pip")
	free := filepath.Join(root, "free", "target")
	rustTarget(t, busy, 96*time.Hour)
	rustTarget(t, work, 96*time.Hour)
	rustTarget(t, free, 96*time.Hour)
	for _, d := range []string{busy, free} {
		os.WriteFile(filepath.Join(d, "debug", ".cargo-lock"), nil, 0o600)
	}
	os.MkdirAll(filepath.Join(work, "checkout", ".git"), 0o700)
	os.MkdirAll(pipCache, 0o700)
	os.WriteFile(filepath.Join(pipCache, "CACHEDIR.TAG"), nil, 0o600) // pip, ccache and others write only this one
	for _, d := range []string{busy, work, free, pipCache} {
		age2(t, d, 96*time.Hour)
	}
	// a running build holds its profile lock
	f, err := os.OpenFile(filepath.Join(busy, "debug", ".cargo-lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	r, err := RustTargets([]string{root}, scratchNow, 72*time.Hour, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Removed, []string{free}) || exists(free) || !exists(busy) || !exists(work) || !exists(pipCache) {
		t.Fatalf("removed %v", r.Removed)
	}
	if len(r.Held) != 2 || r.Held[0].Path != busy || r.Held[1].Path != work {
		t.Fatalf("held %v", r.Held)
	}
}

func TestUnusedImagesNullTags(t *testing.T) {
	got, err := UnusedImages([]byte("sha256:fff 2026-01-01 10:00:00 +0000 UTC null\n"), nil, scratchNow, time.Hour)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v err %v: an image with no tags must give nothing to remove, never \"null\"", got, err)
	}
}
