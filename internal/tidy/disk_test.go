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

// realImages is `docker image inspect --format '{{.Id}} {{.Metadata.LastTagTime}} {{json .RepoTags}}'` as Docker 29.10.1
// with the containerd image store prints it on the owner's Mac (2026-12-06), trimmed to the shapes that matter.
var realImages = []byte(`sha256:b1395aa51b4ec39981883560f1379ea9eba2a1c0719bf8e6477902769316bb79 2025-10-28T05:07:08.740970343Z ["mcr.microsoft.com/mssql/server:2022-latest"]
sha256:0682bf7f1f1750b1b1a38a7ac94a61c8a0492b4abe93049ee0def8b5dedddb1a 2026-10-28T08:27:35.683082221Z ["ghcr.io/orzazade/bakuriders-worker:b6-2217a24","ghcr.io/orzazade/bakuriders-worker:latest"]
sha256:0682bf7f1f1750b1b1a38a7ac94a61c8a0492b4abe93049ee0def8b5dedddb1a 2026-10-28T08:27:35.683082221Z ["ghcr.io/orzazade/bakuriders-worker:b6-2217a24","ghcr.io/orzazade/bakuriders-worker:latest"]
sha256:858f009f9709ce576febc734aa78b8f6d624b82571f9ddb6bda4377c833b3499 2026-09-26T09:42:38.31436226Z ["redis:7.4-alpine"]
sha256:7852c519c638c6f20f9f24e6d998c3be7644d50df9d77c16fe624dbef360073e 2026-09-05T10:05:55.112495929Z ["qebz:local"]
sha256:7c1a8a9a47c780ed0f983770a662f80deb115d95cce3e2daa3d12115b8cd28f0 2026-09-22T19:28:08.160823252Z ["quay.io/testcontainers/ryuk:0.14.0","quay.io/testcontainers/ryuk:0.14.0@sha256:7c1a8a9a47c780ed0f983770a662f80deb115d95cce3e2daa3d12115b8cd28f0"]
sha256:12fa17a231abded2c3b5b715bd252a043678495c588cbe772173991fbdcdf7c8 2026-12-05T09:13:43.776320716Z ["ghcr.io/x/fresh:1"]
sha256:6d2b93856e3fcf7b18ad855a0b51eaba474dc8b79cf554379ea32034797d2acf 2026-10-14T19:18:56.868777587Z ["localhost:5000/mine:1"]
sha256:5c4ebd135af852d816a3001aab881257c03bae1e39123176e54b27e9219fdc63 0001-01-01T00:00:00Z ["axdev.azurecr.io/zero:1"]
sha256:d85b9caca842e8d108582a4483ef28246ddbdfaf2f86f1bae5535f5e68ad78cd 2026-10-04T23:40:56.815393629Z null
`)

func TestUnusedImagesRealDockerOutput(t *testing.T) {
	got, err := UnusedImages(realImages, []string{"sha256:b1395aa51b4ec39981883560f1379ea9eba2a1c0719bf8e6477902769316bb79"}, scratchNow, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// mssql: a container uses it. redis, qebz: no registry host in the name, so they may exist only on this Mac (on the
	// containerd store a local build has RepoDigests too). fresh: pulled 1 day ago. localhost: a local registry.
	// zero: no tag time. null: no tag. The bakuriders id comes twice; the ryuk digest form is the same image.
	b := "sha256:0682bf7f1f1750b1b1a38a7ac94a61c8a0492b4abe93049ee0def8b5dedddb1a"
	want := []ImageTag{{"ghcr.io/orzazade/bakuriders-worker:b6-2217a24", b}, {"ghcr.io/orzazade/bakuriders-worker:latest", b},
		{"quay.io/testcontainers/ryuk:0.14.0", "sha256:7c1a8a9a47c780ed0f983770a662f80deb115d95cce3e2daa3d12115b8cd28f0"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	for _, bad := range []string{"garbage line", "sha256:a 2026-01-01 10:00:00 +0000 UTC [\"x\"]", "sha256:a 2026-01-01T10:00:00Z [x"} {
		if _, err := UnusedImages([]byte(bad+"\n"), nil, scratchNow, time.Hour); err == nil {
			t.Fatalf("%q: a line it cannot read must be an error", bad)
		}
	}
}

func TestRustTargetsRootIsNeverRemoved(t *testing.T) {
	root := filepath.Join(t.TempDir(), "target")
	rustTarget(t, root, 96*time.Hour)
	r, err := RustTargets([]string{root}, scratchNow, 72*time.Hour, nil, false)
	if err != nil || len(r.Removed) != 0 || !exists(root) {
		t.Fatalf("err %v removed %v", err, r.Removed)
	}
}

func TestRustTargetsGlobCharactersKeepTheLockGuard(t *testing.T) {
	root := t.TempDir()
	busy := filepath.Join(root, "a[b", "target")
	rustTarget(t, busy, 96*time.Hour)
	lock := filepath.Join(busy, "debug", ".cargo-lock")
	os.WriteFile(lock, nil, 0o600)
	age2(t, busy, 96*time.Hour)
	f, _ := os.OpenFile(lock, os.O_RDWR, 0)
	defer f.Close()
	syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
	r, err := RustTargets([]string{root}, scratchNow, 72*time.Hour, nil, false)
	if err != nil || len(r.Removed) != 0 || !exists(busy) || len(r.Held) != 1 {
		t.Fatalf("err %v removed %v held %v", err, r.Removed, r.Held)
	}
}

// A build that starts while tidy works (here: in a new profile, after the locks were taken) keeps its folder: tidy
// renames the folder aside under its locks, checks again, and puts it back.
func TestRustTargetsBuildStartingDuringSweepKeepsFolder(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(t *testing.T, aside string) func()
	}{
		{"new profile lock", func(t *testing.T, aside string) func() {
			lock := filepath.Join(aside, "release", ".cargo-lock")
			os.MkdirAll(filepath.Dir(lock), 0o700)
			os.WriteFile(lock, nil, 0o600)
			f, _ := os.OpenFile(lock, os.O_RDWR, 0)
			syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
			return func() { f.Close() }
		}},
		{"waiting build takes an existing lock", func(t *testing.T, aside string) func() {
			f, err := os.OpenFile(filepath.Join(aside, "debug", ".cargo-lock"), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatal(err)
			}
			return func() { f.Close() }
		}},
		{"fresh write", func(t *testing.T, aside string) func() {
			os.WriteFile(filepath.Join(aside, "debug", "new-artifact"), nil, 0o600)
			return func() {}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "w", "target")
			rustTarget(t, dir, 96*time.Hour)
			os.WriteFile(filepath.Join(dir, "debug", ".cargo-lock"), nil, 0o600)
			age2(t, dir, 96*time.Hour)
			var done func()
			afterAside = func(aside string) { done = tc.start(t, aside) }
			defer func() { afterAside = nil }()
			r, err := RustTargets([]string{root}, time.Now().Add(96*time.Hour), 72*time.Hour, nil, false)
			if done != nil {
				defer done()
			}
			if err != nil || len(r.Removed) != 0 || !exists(dir) || len(r.Held) != 1 {
				t.Fatalf("err %v removed %v held %v exists %v", err, r.Removed, r.Held, exists(dir))
			}
			if left, _ := filepath.Glob(filepath.Join(root, "w", "*")); len(left) != 1 {
				t.Fatalf("an aside copy was left behind: %v", left)
			}
		})
	}
}

func TestFromRegistryKeepsLocalRegistries(t *testing.T) {
	for name, want := range map[string]bool{
		"ghcr.io/x/y:1": true, "mcr.microsoft.com/dotnet/sdk:10.0": true, "redis:7": false, "qebz:local": false,
		"localhost:5000/x:1": false, "127.0.0.1:5000/x:1": false, "host.docker.internal:5000/x:1": false, "nas.local/x:1": false,
	} {
		if got := fromRegistry(name); got != want {
			t.Errorf("fromRegistry(%q) = %v, want %v", name, got, want)
		}
	}
}

// A run that died while deleting leaves <dir>.tidy-aside-* without cargo's marker files; the next run removes it,
// and a new sweep of the same folder is not blocked by it.
func TestRustTargetsCleansCrashedAsideAndIsNotBlocked(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "w", "target")
	rustTarget(t, dir, 96*time.Hour)
	left := filepath.Join(root, "w", "target.tidy-aside-123")
	os.MkdirAll(filepath.Join(left, "debug", "deps"), 0o700)
	os.WriteFile(filepath.Join(left, "debug", "deps", "half"), nil, 0o600)
	age2(t, left, 96*time.Hour)
	r, err := RustTargets([]string{root}, scratchNow, 72*time.Hour, nil, false)
	if err != nil || exists(dir) || exists(left) || len(r.Removed) != 2 {
		t.Fatalf("err %v removed %v dir %v left %v", err, r.Removed, exists(dir), exists(left))
	}
}
