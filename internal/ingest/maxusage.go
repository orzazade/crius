package ingest

import (
	"database/sql"
	"strings"

	"github.com/orzazade/crius/internal/quota"
)

// ingestMaxUsage files a live usage reading of every Max row's login (quota.MaxRead, top of internal/quota/maxusage.go)
// as a quota sample of this Mac: the reading needs no statusline and no T3 event, so the guard sees each share while
// only T3 threads and headless runs work (12-07 05:09). A row is read through its folders in order until one reads
// (quota.ReadMaxDir reads only a sign-in of the row's login). A row that cannot be read is a warning naming it and why;
// its share then stays as the other sources left it, and the stale rules judge it as before.
func (r *runner) ingestMaxUsage() {
	if ReadMaxUsage == nil {
		return
	}
	as, err := quota.LoadAccounts(r.home)
	if err != nil {
		r.warn(true, "Max usage not read: %v", err)
		return
	}
	now := clock().UTC()
	for _, a := range as.Rows {
		if a.Plan != "max" || a.Login == "" {
			continue
		}
		var m quota.MaxRead
		var why []string
		read := false
		for _, d := range a.Dirs {
			if m, err = ReadMaxUsage(d, a.Login, now); err == nil {
				read = true
				break
			}
			why = append(why, err.Error())
		}
		if !read {
			r.warn(false, "Max usage of %s not read: %s", a.Name, strings.Join(why, "; "))
			continue
		}
		if err := r.inTx(func(tx *sql.Tx) error { return r.fileMaxRead(tx, a.Login, m, now.Format("2006-01-02T15:04:05Z")) }); err != nil {
			r.warn(true, "Max usage of %s not filed: %v", a.Name, err)
		}
	}
}

// fileMaxRead files m as a quota row of login at ts, measured (a live reading is new).
func (r *runner) fileMaxRead(tx *sql.Tx, login string, m quota.MaxRead, ts string) error {
	key := "usage:" + login + ":" + ts
	var five, fiveReset any
	if m.FivePct != nil && m.FiveReset != nil {
		five, fiveReset = *m.FivePct, m.FiveReset.Unix()
	}
	if _, err := tx.Exec("insert or ignore into quota (source_key, ts, account, session, persona, epoch,"+
		" five_hour_pct, five_reset, seven_day_pct, sample_kind, login, host) values (?,?,'max',null,null,?,?,?,?,?,?,'mac')",
		key, ts, m.SevenReset.Unix(), five, fiveReset, m.SevenPct, quota.UsageKind, login); err != nil {
		return err
	}
	_, err := tx.Exec("insert or ignore into quota_response (source_key, responded) values (?,1)", key)
	return err
}
