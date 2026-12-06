// Package evidence reads a DONE line's evidence file (docs/RULES.md §1.3): `evidence: <path>` in the line's text names
// a regular file of `key: value` lines. bus-post's DONE gate refuses a line whose file fails Problem; crius-ingest
// opens an item from a file that passes it.
package evidence

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Keys are the keys an evidence file must hold, each on a non-empty line. An optional `kind: merge|small` says how
// many independent checkers the item needs (docs/RULES.md §1.4).
var Keys = []string{"item", "sha", "test", "counts", "exit", "where", "readback"}

var (
	pathRe = regexp.MustCompile(`(?:^|\s)evidence:\s*((?:~/|/)[^\s,;·]+)`)
	shaRe  = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
)

// Max is how much of a file is read.
const Max = 64 << 10

// Path gives the evidence path a line's text names, with ~/ expanded, or "" when it names none.
func Path(text string) string {
	m := pathRe.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	p := strings.TrimRight(m[1], ").,;") // a path that ends a sentence or a bracket
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(h, p[2:])
		}
	}
	return p
}

// ErrNotRegular is the error of a path that is no regular file.
var ErrNotRegular = errors.New("is not a regular file")

// ReadSmall reads the first 64 KB of a regular file, and gives its stat. It opens with O_NONBLOCK, so a FIFO never
// blocks the open, and checks the file it opened (not a path that could change between a stat and the open).
func ReadSmall(p string) ([]byte, os.FileInfo, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s %w", p, ErrNotRegular)
	}
	b, err := io.ReadAll(io.LimitReader(f, Max))
	return b, info, err
}

// Read gives the first non-empty value of each key in the file at p, and the file's modification time. Its error says
// what was wrong in words.
func Read(p string) (map[string]string, time.Time, error) {
	b, info, err := ReadSmall(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, time.Time{}, fmt.Errorf("no evidence file at %s", p)
	case errors.Is(err, ErrNotRegular):
		return nil, time.Time{}, err
	case err != nil:
		return nil, time.Time{}, fmt.Errorf("could not read %s: %v", p, err)
	}
	got := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok {
			if k = strings.TrimSpace(k); got[k] == "" {
				got[k] = strings.TrimSpace(v)
			}
		}
	}
	return got, info.ModTime(), nil
}

// Problem gives what keeps the values read from p from being evidence, or "": a key missing, an exit other than 0 or a
// sha that is no git sha.
func Problem(p string, got map[string]string) string {
	var lacks []string
	for _, k := range Keys {
		if got[k] == "" {
			lacks = append(lacks, k)
		}
	}
	switch {
	case len(lacks) > 0:
		return fmt.Sprintf("%s lacks %s", p, strings.Join(lacks, ", "))
	case got["exit"] != "0":
		return fmt.Sprintf("%s: exit is %s, not 0", p, got["exit"])
	case !shaRe.MatchString(got["sha"]):
		return fmt.Sprintf("%s: sha %q is not a git sha", p, got["sha"])
	}
	return ""
}
