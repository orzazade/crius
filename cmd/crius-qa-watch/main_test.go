package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/testutil"
)

// busPost is the real bus-post, built once: a fake one would hide the bus's own rules (the 300-rune cut, the role format,
// a log that is only a copy).
var busPost string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "qa-watch-bus-post")
	if err != nil {
		panic(err)
	}
	busPost = filepath.Join(dir, "bus-post")
	if out, err := exec.Command("go", "build", "-o", busPost, "../bus-post").CombinedOutput(); err != nil {
		panic(fmt.Sprintf("building bus-post: %v\n%s", err, out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type fakeComment struct {
	id          int64
	name, email string
	text        string
}

// rig is a Crius home with the real bus-post, a config, and a fake az that serves the comments of each work item. No
// network: every az call goes to the fake, which also fails the test on any call that is not a read.
type rig struct {
	home     string
	now      time.Time
	me       string
	comments map[string][]fakeComment
	fail     map[string]error // work item -> the error its comments read gives
	calls    [][]string
	pageSize int            // comments per page (0: one page)
	short    int            // how many more comments totalCount says than there are
	deleted  map[int64]bool // comment ids the API marks deleted
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root, home := testutil.Temp(t)
	t.Setenv("HOME", root)            // bus-post looks for live sessions under HOME: none here
	t.Setenv("PATH", "/usr/bin:/bin") // no tmux: bus-post must not type into a real window
	for _, d := range []string{"bin", "bus", "state"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(busPost, filepath.Join(home, "bin", "bus-post")); err != nil {
		t.Fatal(err)
	}
	for _, log := range []string{"qademo.log", "crius.log"} {
		if err := os.WriteFile(filepath.Join(home, "bus", log), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	testutil.Write(t, filepath.Join(home, "state", "qa-watch.tsv"), "# work items handed to QA\n\nqademo 97775\n")
	return &rig{home: home, now: time.Date(2026, 12, 11, 18, 30, 0, 0, time.Local), me: "Owner@Example.com",
		comments: map[string][]fakeComment{}, fail: map[string]error{}, deleted: map[int64]bool{}}
}

func (r *rig) az(_ context.Context, args ...string) ([]byte, error) {
	r.calls = append(r.calls, args)
	j := strings.Join(args, " ")
	for _, w := range []string{"create", "update", "delete", "add", "remove"} {
		if slices.Contains(args, w) {
			panic("az write: " + j)
		}
	}
	if i := slices.Index(args, "--http-method"); i >= 0 && args[i+1] != "GET" {
		panic("az write: " + j)
	}
	switch {
	case strings.HasPrefix(j, "account show"):
		return []byte(r.me + "\n"), nil
	case strings.HasPrefix(j, "boards work-item show"):
		return []byte("Demo Project\n"), nil
	case strings.HasPrefix(j, "devops invoke"):
		var wi string
		start := 0
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "workItemId="); ok {
				wi = v
			}
			if v, ok := strings.CutPrefix(a, "continuationToken=p"); ok {
				start, _ = strconv.Atoi(v)
			}
		}
		if !slices.Contains(args, "project=Demo Project") || !slices.Contains(args, "includeDeleted=true") {
			panic("comments read without the project or deleted ones: " + j)
		}
		if err := r.fail[wi]; err != nil {
			return nil, err
		}
		type by struct {
			DisplayName string `json:"displayName"`
			UniqueName  string `json:"uniqueName"`
		}
		type c struct {
			ID          int64  `json:"id"`
			Text        string `json:"text"`
			IsDeleted   bool   `json:"isDeleted,omitempty"`
			CreatedDate string `json:"createdDate"`
			CreatedBy   by     `json:"createdBy"`
		}
		page := struct {
			TotalCount        int    `json:"totalCount"`
			ContinuationToken string `json:"continuationToken,omitempty"`
			Comments          []c    `json:"comments"`
		}{Comments: []c{}, TotalCount: len(r.comments[wi]) + r.short}
		all := r.comments[wi]
		end := len(all)
		if r.pageSize > 0 && start+r.pageSize < end {
			end = start + r.pageSize
			page.ContinuationToken = "p" + strconv.Itoa(end)
		}
		for _, x := range all[start:end] {
			page.Comments = append(page.Comments, c{x.id, x.text, r.deleted[x.id], "2026-12-11T18:19:00Z", by{x.name, x.email}})
		}
		return json.Marshal(page)
	}
	panic("unexpected az call: " + j)
}

func (r *rig) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(r.home, r.now, args, r.az, &out)
	return out.String(), err
}

// lines is every line on a bus log here, without its time stamp.
func (r *rig) lines(t *testing.T, log string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.home, "bus", log))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l != "" {
			_, rest, _ := strings.Cut(l, " ")
			got = append(got, rest)
		}
	}
	return got
}

func (r *rig) seen(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(r.home, "state", "qa-watch-seen.tsv"))
	return string(b)
}

const qa, qaMail = "Victoria Olehnovich", "victoria@example.com"

// Escape 12-11: QA posted rows 53-58 on 97775 at 18:19 and nobody saw them for 4 hours. A new comment by QA on a work
// item seen before makes one NEED to the team's lead, its text plain (HTML gone, white space collapsed, 120 runes).
func TestANewQACommentPostsOneNeed(t *testing.T) {
	r := newRig(t)
	r.comments["97775"] = []fakeComment{{100, qa, qaMail, "<div>old</div>"}}
	if out, err := r.run(t); err != nil {
		t.Fatalf("first run: %v\n%s", err, out)
	}
	long := strings.Repeat("x", 200)
	r.comments["97775"] = append(r.comments["97775"], fakeComment{101, qa, qaMail,
		"<div>Rows&nbsp;53-58 <b>fail</b>:</div>\n<p>  see   table  </p>" + long})
	if out, err := r.run(t); err != nil {
		t.Fatalf("second run: %v\n%s", err, out)
	}
	plain := "Rows 53-58 fail : see table " + long
	want := "NEED crius:qa-watch -> qademo:lead — new QA comment 97775#101 by " + qa + ": " + string([]rune(plain)[:120])
	if got := r.lines(t, "qademo.log"); !slices.Equal(got, []string{want}) {
		t.Fatalf("qademo.log:\n got %q\nwant %q", got, []string{want})
	}
	if got := r.lines(t, "crius.log"); len(got) != 0 {
		t.Fatalf("crius.log: %q", got)
	}
}

// The same comment on the next run posts nothing again.
func TestTheSameCommentNextRunPostsNothing(t *testing.T) {
	r := newRig(t)
	r.comments["97775"] = []fakeComment{{100, qa, qaMail, "old"}}
	r.run(t)
	r.comments["97775"] = append(r.comments["97775"], fakeComment{101, qa, qaMail, "rows 53-58"})
	for i := range 3 {
		if out, err := r.run(t); err != nil {
			t.Fatalf("run %d: %v\n%s", i, err, out)
		}
	}
	if got := r.lines(t, "qademo.log"); len(got) != 1 {
		t.Fatalf("want one NEED over three runs, got %q", got)
	}
}

// Our agents post as the owner's own account: a comment by the signed-in az user (any case) posts nothing, and is
// marked seen.
func TestACommentByTheSignedInUserPostsNothing(t *testing.T) {
	r := newRig(t)
	r.comments["97775"] = []fakeComment{{100, qa, qaMail, "old"}}
	r.run(t)
	r.comments["97775"] = append(r.comments["97775"], fakeComment{101, "Owner", "owner@example.COM", "handed to QA"})
	if out, err := r.run(t); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := r.lines(t, "qademo.log"); len(got) != 0 {
		t.Fatalf("our own comment was posted: %q", got)
	}
	if !strings.Contains(r.seen(t), "101") {
		t.Fatalf("our own comment is not marked seen:\n%s", r.seen(t))
	}
}

// First sight of a work item records its comments as seen and posts nothing (no flood of old comments).
func TestFirstSightRecordsCommentsWithoutPosting(t *testing.T) {
	r := newRig(t)
	r.comments["97775"] = []fakeComment{{100, qa, qaMail, "a"}, {101, qa, qaMail, "b"}, {102, qa, qaMail, "c"}}
	if out, err := r.run(t); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := append(r.lines(t, "qademo.log"), r.lines(t, "crius.log")...); len(got) != 0 {
		t.Fatalf("first sight posted: %q", got)
	}
	for _, id := range []string{"100", "101", "102"} {
		if !strings.Contains(r.seen(t), id) {
			t.Fatalf("comment %s not recorded:\n%s", id, r.seen(t))
		}
	}
	if _, err := r.run(t); err != nil {
		t.Fatal(err)
	}
	if got := r.lines(t, "qademo.log"); len(got) != 0 {
		t.Fatalf("second run posted old comments: %q", got)
	}
}

// An az failure is loud: one ALERT to Crius naming the cause, the run fails, and nothing is marked seen; the same cause
// again that day says nothing more, and the next day says it again.
func TestAnAzFailureIsLoudAndMarksNothingSeen(t *testing.T) {
	r := newRig(t)
	r.comments["97775"] = []fakeComment{{100, qa, qaMail, "old"}}
	r.run(t)
	before := r.seen(t)
	r.comments["97775"] = append(r.comments["97775"], fakeComment{101, qa, qaMail, "new"})
	r.fail["97775"] = errors.New("az devops invoke: exit status 1: ERROR: TF400813: not authorized")
	if _, err := r.run(t); err == nil {
		t.Fatal("an az failure ran clean")
	}
	got := r.lines(t, "crius.log")
	if len(got) != 1 || !strings.HasPrefix(got[0], "ALERT crius:qa-watch -> crius:lead — ") || !strings.Contains(got[0], "TF400813") ||
		!strings.Contains(got[0], "97775") {
		t.Fatalf("crius.log: %q", got)
	}
	if r.seen(t) != before {
		t.Fatalf("seen changed on a failed read:\nwas %s\nnow %s", before, r.seen(t))
	}
	if q := r.lines(t, "qademo.log"); len(q) != 0 {
		t.Fatalf("qademo.log: %q", q)
	}
	r.now = r.now.Add(30 * time.Minute)
	r.run(t)
	if got := r.lines(t, "crius.log"); len(got) != 1 {
		t.Fatalf("the same cause twice in a day: %q", got)
	}
	r.now = r.now.Add(24 * time.Hour)
	r.run(t)
	if got := r.lines(t, "crius.log"); len(got) != 2 {
		t.Fatalf("the next day said nothing: %q", got)
	}
	delete(r.fail, "97775")
	if out, err := r.run(t); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if q := r.lines(t, "qademo.log"); len(q) != 1 || !strings.Contains(q[0], "97775#101") {
		t.Fatalf("after the fix the new comment is not posted: %q", q)
	}
}

// A config that cannot be read is loud too, never a quiet "no new comments".
func TestAnUnreadableConfigIsLoud(t *testing.T) {
	r := newRig(t)
	for name, body := range map[string]string{"missing": "", "bad line": "qademo 97775 extra\n", "empty": "# nothing\n"} {
		os.Remove(filepath.Join(r.home, "state", "qa-watch-alerts.tsv"))
		os.WriteFile(filepath.Join(r.home, "bus", "crius.log"), nil, 0o600)
		cfg := filepath.Join(r.home, "state", "qa-watch.tsv")
		os.Remove(cfg)
		if name != "missing" {
			testutil.Write(t, cfg, body)
		}
		if _, err := r.run(t); err == nil {
			t.Fatalf("%s: ran clean", name)
		}
		if got := r.lines(t, "crius.log"); len(got) != 1 || !strings.Contains(got[0], "qa-watch.tsv") {
			t.Fatalf("%s: crius.log %q", name, got)
		}
	}
}

// The dry run reads ADO and prints what it would post; it posts nothing and writes no state.
func TestDryRunPostsAndWritesNothing(t *testing.T) {
	r := newRig(t)
	r.comments["97775"] = []fakeComment{{100, qa, qaMail, "old"}}
	r.run(t)
	before := r.seen(t)
	r.comments["97775"] = append(r.comments["97775"], fakeComment{101, qa, qaMail, "rows 53-58 fail"})
	out, err := r.run(t, "-dry-run")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "would post NEED qademo:lead: new QA comment 97775#101 by "+qa+": rows 53-58 fail") {
		t.Fatalf("output:\n%s", out)
	}
	if got := r.lines(t, "qademo.log"); len(got) != 0 {
		t.Fatalf("dry run posted %q", got)
	}
	if r.seen(t) != before {
		t.Fatal("dry run wrote the seen state")
	}
}

// A team whose live bus is on another machine names its bus-post command and that machine's log on its line.
func TestAConfiguredBusIsUsed(t *testing.T) {
	r := newRig(t)
	far := filepath.Join(r.home, "far", "qademo.log")
	testutil.Write(t, far, "")
	testutil.Write(t, filepath.Join(r.home, "bus", "qademo.log.remote"), "use the far wrapper\n")
	testutil.Write(t, filepath.Join(r.home, "state", "qa-watch.tsv"), "qademo 97775 "+busPost+" "+far+" # far bus\n")
	r.comments["97775"] = []fakeComment{{100, qa, qaMail, "old"}}
	r.run(t)
	r.comments["97775"] = append(r.comments["97775"], fakeComment{101, qa, qaMail, "new"})
	if out, err := r.run(t); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if b := testutil.Read(t, far); !strings.Contains(b, "NEED crius:qa-watch -> qademo:lead — new QA comment 97775#101") {
		t.Fatalf("far log: %q", b)
	}
}

// Review P1: Homebrew's az is a bash script that starts python without exec. At the time limit the whole group goes, so
// a hung az cannot hold the run (and its lock) for good with no ALERT.
func TestAHungAzIsStoppedAtItsTimeLimit(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "az")
	testutil.Write(t, fake, "#!/bin/bash\nsleep 20\necho late\n")
	if err := os.Chmod(fake, 0o755); err != nil {
		t.Fatal(err)
	}
	old := azBin
	azBin = fake
	t.Cleanup(func() { azBin = old })
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := realAz(ctx, "account", "show")
	if took := time.Since(start); err == nil || took > 10*time.Second {
		t.Fatalf("a hung az held the run %v (err %v)", took.Round(time.Second), err)
	}
}

// Review P2: the Quotes bus on the Legion has bus-post's hex guard, and SAY_NOT_SHA does not travel through the ssh
// wrapper. A hex word in QA's text (an image tag) is cut below the guard, so the line is taken and the comment seen.
func TestAHexWordInTheCommentDoesNotStopTheLine(t *testing.T) {
	r := newRig(t)
	repo := testutil.GitRepo(t, filepath.Join(t.TempDir(), "repo"))
	testutil.Write(t, filepath.Join(r.home, "bus.toml"), "[projects.qademo]\nsha_repos = [\""+repo+"\"]\n")
	wrap := filepath.Join(r.home, "bin", "bus-post-far") // like bus-post-legion: no environment reaches the far bus-post
	testutil.Write(t, wrap, "#!/bin/sh\nexec /usr/bin/env -u SAY_NOT_SHA "+busPost+" \"$@\"\n")
	if err := os.Chmod(wrap, 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(r.home, "bus", "qademo.log")
	testutil.Write(t, filepath.Join(r.home, "state", "qa-watch.tsv"), "qademo 97775 "+wrap+" "+log+"\n")
	r.comments["97775"] = []fakeComment{{100, qa, qaMail, "old"}}
	r.run(t)
	r.comments["97775"] = append(r.comments["97775"], fakeComment{101, qa, qaMail, "image 3f9a2b1cde77 still shows row 53"})
	if out, err := r.run(t); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := r.lines(t, "qademo.log"); len(got) != 1 || !strings.HasSuffix(got[0], ": image 3f9a2b1… still shows row 53") {
		t.Fatalf("qademo.log: %q", got)
	}
}

// Comments on several pages are all read (continuationToken); a deleted comment is not posted and does not break the
// count; a read that ends short of totalCount is loud and marks nothing.
func TestEveryPageIsReadAndAShortReadIsLoud(t *testing.T) {
	r := newRig(t)
	r.pageSize = 2
	r.comments["97775"] = []fakeComment{{100, qa, qaMail, "a"}, {101, qa, qaMail, "b"}, {102, qa, qaMail, "c"}}
	r.run(t)
	r.comments["97775"] = append(r.comments["97775"], fakeComment{103, qa, qaMail, "gone"}, fakeComment{104, qa, qaMail, "on page three"})
	r.deleted[103] = true
	if out, err := r.run(t); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := r.lines(t, "qademo.log"); len(got) != 1 || !strings.Contains(got[0], "97775#104 by "+qa+": on page three") {
		t.Fatalf("qademo.log: %q", got)
	}
	before := r.seen(t)
	r.short = 1
	r.comments["97775"] = append(r.comments["97775"], fakeComment{105, qa, qaMail, "x"})
	if _, err := r.run(t); err == nil {
		t.Fatal("a short read ran clean")
	}
	if got := r.lines(t, "crius.log"); len(got) != 1 || !strings.Contains(got[0], "read 6 comments of 7") {
		t.Fatalf("crius.log: %q", got)
	}
	if r.seen(t) != before || len(r.lines(t, "qademo.log")) != 1 {
		t.Fatal("a short read marked or posted")
	}
}

// A line the bus refuses (a log here that is only a copy of a bus elsewhere) is loud, and the comment stays unseen so
// the next run, with the bus fixed, posts it.
func TestARefusedLineLeavesTheCommentUnseen(t *testing.T) {
	r := newRig(t)
	r.comments["97775"] = []fakeComment{{100, qa, qaMail, "old"}}
	r.run(t)
	testutil.Write(t, filepath.Join(r.home, "bus", "qademo.log.remote"), "use the far wrapper\n")
	r.comments["97775"] = append(r.comments["97775"], fakeComment{101, qa, qaMail, "new"})
	if _, err := r.run(t); err == nil {
		t.Fatal("a refused line ran clean")
	}
	if got := r.lines(t, "crius.log"); len(got) != 1 || !strings.Contains(got[0], "comment 101") {
		t.Fatalf("crius.log: %q", got)
	}
	if strings.Contains(r.seen(t), "101") {
		t.Fatal("a comment not posted is marked seen")
	}
	os.Remove(filepath.Join(r.home, "bus", "qademo.log.remote"))
	if out, err := r.run(t); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := r.lines(t, "qademo.log"); len(got) != 1 || !strings.Contains(got[0], "97775#101") {
		t.Fatalf("qademo.log: %q", got)
	}
}
