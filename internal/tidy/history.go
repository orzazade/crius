package tidy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Sizes gives the bytes each folder's files take on the disk (blocks, as du counts them; APFS clones and hard links
// are counted in each place, so compare a folder with its own past, not with df). A folder that does not exist has no
// size. unread counts the folders inside that could not be read, so a partial count is never shown as a full one.
// Like du -x it stays on the folder's own volume: a mounted image below it (Xcode mounts device images under
// Library/Developer/CoreDevice) is not on this disk (11-30: it showed 31.8 GB for a folder that holds under 1 GB).
func Sizes(paths []string) (map[string]int64, int) {
	sizes := map[string]int64{}
	unread := 0
	for _, p := range paths {
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var n int64
		var dev uint64 // st.Dev is int32 on darwin and uint64 on linux
		seenDev := false
		filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				unread++
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil // gone since the listing
			}
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				if !seenDev {
					dev, seenDev = uint64(st.Dev), true
				} else if uint64(st.Dev) != dev {
					if d.IsDir() {
						return fs.SkipDir
					}
					return nil
				}
				n += st.Blocks * 512
			}
			return nil
		})
		sizes[p] = n
	}
	return sizes, unread
}

// HistoryLine is one row of disk-history.tsv: the time, free GB, then the five biggest folders as "GB path (+growth
// since prev)", the three that grew most (0.5 GB or more) as "grew: +GB path, …", and "unread: N" when folders could
// not be read.
func HistoryLine(at time.Time, free int64, sizes, prev map[string]int64, unread int) string {
	paths := make([]string, 0, len(sizes))
	for p := range sizes {
		paths = append(paths, p)
	}
	sort.Slice(paths, func(i, j int) bool {
		if sizes[paths[i]] != sizes[paths[j]] {
			return sizes[paths[i]] > sizes[paths[j]]
		}
		return paths[i] < paths[j]
	})
	cols := []string{at.Format(time.RFC3339), gb(free)}
	for i, p := range paths {
		if i == 5 {
			break
		}
		grew := "new"
		if was, ok := prev[p]; ok {
			grew = fmt.Sprintf("%+.1f", float64(sizes[p]-was)/1e9)
		}
		cols = append(cols, fmt.Sprintf("%s %s (%s)", gb(sizes[p]), p, grew))
	}
	var grew []string
	sort.Slice(paths, func(i, j int) bool {
		return sizes[paths[i]]-prev[paths[i]] > sizes[paths[j]]-prev[paths[j]]
	})
	for _, p := range paths {
		was, ok := prev[p]
		if !ok || sizes[p]-was < 0.5e9 || len(grew) == 3 {
			continue
		}
		grew = append(grew, fmt.Sprintf("%+.1f %s", float64(sizes[p]-was)/1e9, p))
	}
	if len(grew) > 0 {
		cols = append(cols, "grew: "+strings.Join(grew, ", "))
	}
	if unread > 0 {
		cols = append(cols, fmt.Sprintf("unread: %d", unread))
	}
	return strings.Join(cols, "\t")
}

func gb(n int64) string { return fmt.Sprintf("%.1f", float64(n)/1e9) }
