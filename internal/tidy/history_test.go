package tidy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Owner 11-30: "it was 100 GB free a couple of days ago". Each hour one line says the free space and the five
// biggest watched folders with how much each grew since the last line, so "where did the space go" has an answer.
func TestHistoryLineNamesTheBiggestFoldersAndTheirGrowth(t *testing.T) {
	at := time.Date(2026, 11, 30, 18, 0, 0, 0, time.FixedZone("+04", 4*3600))
	sizes := map[string]int64{"/a": 30e9, "/b": 5e9, "/c": 20e9, "/d": 1e9, "/e": 2e9, "/f": 3e9}
	prev := map[string]int64{"/a": 28e9, "/c": 20e9}
	got := HistoryLine(at, 24.6e9, sizes, prev, 0)
	want := "2026-11-30T18:00:00+04:00\t24.6\t30.0 /a (+2.0)\t20.0 /c (+0.0)\t5.0 /b (new)\t3.0 /f (new)\t2.0 /e (new)\tgrew: +2.0 /a"
	if got != want {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
	// Review P3: a small folder that jumped shows too, though it is not in the top five by size.
	sizes["/g"], prev["/g"] = 1.5e9, 0.2e9
	if got := HistoryLine(at, 24.6e9, sizes, prev, 0); !strings.HasSuffix(got, "\tgrew: +2.0 /a, +1.3 /g") {
		t.Fatalf("%q", got)
	}
	delete(sizes, "/g")
	if got := HistoryLine(at, 1e9, map[string]int64{"/a": 1e9}, nil, 2); !strings.HasSuffix(got, "\t1.0 /a (new)\tunread: 2") {
		t.Fatalf("%q", got)
	}
}

// Sizes counts the blocks a folder's files take, and a folder it cannot read is counted, never silently zero.
func TestSizesCountsBlocksAndUnreadFolders(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "a")
	if err := os.MkdirAll(filepath.Join(a, "locked"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a, "f"), make([]byte, 100_000), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(a, "locked"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(a, "locked"), 0o700) })
	got, unread := Sizes([]string{a, filepath.Join(root, "missing")})
	if got[a] < 100_000 || unread != 1 {
		t.Fatalf("sizes %v unread %d", got, unread)
	}
	if _, ok := got[filepath.Join(root, "missing")]; ok {
		t.Fatal("a missing folder has a size")
	}
}

// 11-30: the first history line showed Library/Developer/CoreDevice at 31.8 GB; it holds under 1 GB, the rest was
// device images Xcode mounts below it. Like du -x, Sizes counts only the folder's own volume.
func TestSizesStaysOnTheFolderVolume(t *testing.T) {
	if _, err := exec.LookPath("hdiutil"); err != nil {
		t.Skip("no hdiutil")
	}
	root := t.TempDir()
	img := filepath.Join(root, "x.dmg")
	if out, err := exec.Command("hdiutil", "create", "-quiet", "-size", "20m", "-fs", "HFS+", "-volname", "t", img).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	mnt := filepath.Join(root, "a", "mnt")
	if err := os.MkdirAll(mnt, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("hdiutil", "attach", "-quiet", "-nobrowse", "-mountpoint", mnt, img).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	t.Cleanup(func() { exec.Command("hdiutil", "detach", "-quiet", "-force", mnt).Run() })
	if err := os.WriteFile(filepath.Join(mnt, "big"), make([]byte, 10_000_000), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ := Sizes([]string{filepath.Join(root, "a")})
	if n := got[filepath.Join(root, "a")]; n > 1_000_000 {
		t.Fatalf("counted the mounted volume: %d bytes", n)
	}
}
