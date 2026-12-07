package workers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/behzodhalil/yawl/internal/proto"
	"github.com/behzodhalil/yawl/internal/server/app"
	"github.com/behzodhalil/yawl/internal/server/deploy"
	"github.com/behzodhalil/yawl/internal/server/store/db"
)

const (
	rehearseLimitBytes    = 2 << 30
	rehearsalBackupMaxAge = 26 * time.Hour
	rehearsalRestoreLimit = time.Hour
	rehearsalSendMargin   = 5 * time.Minute
	longLock              = 5 * time.Second
	replayedShown         = 5
	backupTimeLayout      = "2006-01-02 15:04 UTC"
)

func (r *Runner) releaseArgs(ctx context.Context, j *job) (proto.ReleaseArgs, error) {
	vars, err := r.vars(ctx, j)
	if err != nil {
		return proto.ReleaseArgs{}, err
	}
	nets, err := RefNetworks(ctx, r.St.Q, j.svc.EnvironmentID, j.svc.ID)
	if err != nil {
		return proto.ReleaseArgs{}, err
	}
	return proto.ReleaseArgs{CPUCores: j.svc.Cpu, MemoryBytes: j.svc.Memory, Project: j.svc.Project, Env: j.svc.Env, Service: j.svc.Name, Image: j.d.Image, Kind: j.svc.Kind, Deploy: j.d.ID,
		Port: int(j.svc.Port), Cmd: j.release, Vars: vars, Timeout: time.Duration(j.svc.ReleaseTimeoutMs) * time.Millisecond, Volumes: j.volumes(), Networks: nets}, nil
}

func skippedRehearsal(note string) proto.Result {
	return proto.Result{OK: true, Output: "Skipped: " + note}
}

func gigabytes(n int64) string { return fmt.Sprintf("%.1f GB", float64(n)/(1<<30)) }

func secs(ms int64) string { return fmt.Sprintf("%.1f s", float64(ms)/1000) }

func backupBytes(b db.Backup) int64 {
	var stats proto.DBStats
	if json.Unmarshal([]byte(b.StatsJson), &stats) == nil && stats.SizeBytes > 0 {
		return stats.SizeBytes
	}
	return b.Size
}

func backupStart(b db.Backup) time.Time {
	if b.StartedAt.Valid {
		return time.UnixMilli(b.StartedAt.Int64).UTC()
	}
	return time.UnixMilli(b.CreatedAt).UTC()
}

type rehearsedBackup struct {
	name string
	at   time.Time
}

func (r *Runner) rehearse(ctx context.Context, j *job) (proto.Result, error) {
	if j.done[deploy.StepSnapshot] || j.done[deploy.StepRelease] || j.done[deploy.StepStopOld] {
		return skippedRehearsal("this deploy had passed its snapshot before rehearsals came to this panel."), nil
	}
	if len(j.linked) == 0 {
		return skippedRehearsal(fmt.Sprintf("%s refers to no Postgres database in %s, so there is nothing to rehearse.", j.svc.Name, j.svc.Env)), nil
	}
	rows, err := r.St.Q.EnvVarsFor(ctx, db.EnvVarsForParams{EnvironmentID: j.svc.EnvironmentID, ServiceID: j.svc.ID})
	if err != nil {
		return proto.Result{}, err
	}
	var dbs []proto.RehearseDB
	var from []rehearsedBackup
	drillsOn := app.DrillsOn(ctx, r.St.Q)
	for _, l := range j.linked {
		if !drillsOn || l.Drill != 1 {
			return skippedRehearsal("restore drills are off for " + l.Name + ", and a rehearsal restores what a drill would."), nil
		}
		b, err := r.St.Q.LatestDrillableBackup(ctx, db.LatestDrillableBackupParams{ServiceID: l.ID})
		if errors.Is(err, sql.ErrNoRows) {
			return skippedRehearsal(l.Name + " has no backup this server can restore yet; rehearsals start after its next nightly backup."), nil
		} else if err != nil {
			return proto.Result{}, err
		}
		if size := backupBytes(b); size > rehearseLimitBytes && j.d.Rehearse != 1 {
			return skippedRehearsal(fmt.Sprintf("%s's newest backup holds %s, over the %s limit for a rehearsal on every deploy; deploy with --rehearse (or Deploy with rehearsal) to rehearse anyway.",
				l.Name, gigabytes(size), gigabytes(rehearseLimitBytes))), nil
		}
		at := backupStart(b)
		if r.Now().Sub(at) > rehearsalBackupMaxAge {
			return skippedRehearsal(fmt.Sprintf("%s's newest backup this server can restore started %s, more than %d hours ago.", l.Name, at.Format(backupTimeLayout), int(rehearsalBackupMaxAge.Hours()))), nil
		}
		var keys []string
		for _, v := range rows {
			if v.Ref != "" && strings.TrimSuffix(v.Ref, ".url") == l.Name {
				keys = append(keys, v.Key)
			}
		}
		dbs = append(dbs, proto.RehearseDB{Name: l.Name, Version: int(l.Version), Vars: keys, Key: b.ObjectKey, SHA256: b.Sha256, DrillKey: b.DrillKey, SizeBytes: backupBytes(b), RolesSHA256: b.RolesSha256})
		from = append(from, rehearsedBackup{l.Name, at})
	}
	storage, err := storageFrom(ctx, r.St.Q, r.V)
	if err != nil {
		return skippedRehearsal("backup storage: " + err.Error()), nil
	}
	release, err := r.releaseArgs(ctx, j)
	if c, ok := err.(errCause); ok {
		return skippedRehearsal(string(c)), nil
	} else if err != nil {
		return proto.Result{}, err
	}
	res, err := r.send(ctx, j, string(deploy.StepRehearse), proto.CmdRehearse, proto.RehearseArgs{Release: release, Storage: storage, Databases: dbs},
		release.Timeout+rehearsalRestoreLimit+rehearsalSendMargin)
	if err != nil && ctx.Err() == nil {
		return skippedRehearsal("the agent did not answer: " + err.Error()), nil
	}
	if err != nil || !res.OK {
		if err == nil && res.Cause == "unknown command "+proto.CmdRehearse {
			return skippedRehearsal("the agent on " + r.serverName(ctx, j) + " cannot rehearse yet; it can once it follows the panel's update."), nil
		}
		return res, err
	}
	var data proto.RehearseData
	if err := json.Unmarshal(res.Data, &data); err != nil {
		return skippedRehearsal("the agent's answer could not be read."), nil
	}
	if data.Skipped != "" {
		return skippedRehearsal(data.Skipped), nil
	}
	replayed, err := r.St.Q.ReleasesSince(ctx, db.ReleasesSinceParams{ServiceID: j.svc.ID, FinishedAt: sql.NullInt64{Int64: oldest(from).UnixMilli(), Valid: true}})
	if err != nil {
		return proto.Result{}, err
	}
	res.Output = rehearsalReport(from, data, replayed)
	return res, nil
}

func (r *Runner) serverName(ctx context.Context, j *job) string {
	if s, err := r.St.Q.GetServer(ctx, j.svc.ServerID); err == nil {
		return s.Name
	}
	return j.svc.ServerID
}

func oldest(from []rehearsedBackup) time.Time {
	t := from[0].at
	for _, b := range from[1:] {
		if b.at.Before(t) {
			t = b.at
		}
	}
	return t
}

func blocks(mode string) string {
	if mode == "AccessExclusiveLock" {
		return "reads and writes"
	}
	return "writes"
}

func lockName(l proto.TableLock, databases int) string {
	if databases > 1 {
		return l.Database + ": " + l.Table
	}
	return l.Table
}

func longLocks(data proto.RehearseData, databases int) []string {
	var out []string
	for _, l := range data.Locks {
		if time.Duration(l.HeldMs)*time.Millisecond >= longLock {
			out = append(out, fmt.Sprintf("%s was locked against %s for %s; in production every query on it waits that long.", lockName(l, databases), blocks(l.Mode), secs(l.HeldMs)))
		}
	}
	return out
}

func rehearsalReport(from []rehearsedBackup, data proto.RehearseData, replayed []db.ReleasesSinceRow) string {
	var lines []string
	if len(from) == 1 {
		lines = append(lines, fmt.Sprintf("Rehearsed on a copy of %s from its backup of %s.", from[0].name, from[0].at.Format(backupTimeLayout)))
	} else {
		var each []string
		for _, b := range from {
			each = append(each, fmt.Sprintf("%s (backup of %s)", b.name, b.at.Format(backupTimeLayout)))
		}
		lines = append(lines, "Rehearsed on copies of "+strings.Join(each, " and ")+".")
	}
	lines = append(lines, fmt.Sprintf("Restore %s, release %s.", secs(data.RestoreMs), secs(data.ReleaseMs)))
	if len(data.Locks) == 0 && data.Unmeasured == "" {
		lines = append(lines, "No table was locked against reads or writes.")
	}
	width := 0
	for _, l := range data.Locks {
		width = max(width, len(lockName(l, len(from))))
	}
	for _, l := range data.Locks {
		lines = append(lines, fmt.Sprintf("%-*s  %s (blocks %s)  %s", width, lockName(l, len(from)), l.Mode, blocks(l.Mode), secs(l.HeldMs)))
	}
	for _, w := range longLocks(data, len(from)) {
		lines = append(lines, "warning: "+w)
	}
	if data.Unmeasured != "" {
		lines = append(lines, "Locks not measured: "+data.Unmeasured+".")
	}
	switch n := len(replayed); n {
	case 0:
		lines = append(lines, "No release ran in production after this backup.")
	default:
		var ids []string
		for _, d := range replayed[:min(n, replayedShown)] {
			ids = append(ids, d.DeployID)
		}
		if n > replayedShown {
			ids = append(ids, fmt.Sprintf("and %d more", n-replayedShown))
		}
		what, it := fmt.Sprintf("%d releases", n), "them"
		if n == 1 {
			what, it = "1 release", "it"
		}
		lines = append(lines, fmt.Sprintf("%s ran in production after this backup (%s); the rehearsal ran %s again on the copy first.", what, strings.Join(ids, ", "), it))
	}
	return strings.Join(lines, "\n")
}

func rehearsalWarnings(ctx context.Context, q *db.Queries, now int64, j *job, res proto.Result) error {
	var data proto.RehearseData
	if len(res.Data) == 0 || json.Unmarshal(res.Data, &data) != nil {
		return nil
	}
	long := longLocks(data, len(j.linked))
	for _, w := range long {
		if err := app.Event(ctx, q, now, "deploy.warning", j.d.ID, "system", map[string]string{"service": j.svc.ID, "text": "Rehearsal: " + w}); err != nil {
			return err
		}
	}
	if len(long) == 0 {
		return nil
	}
	label := j.svc.Project + "/" + j.svc.Env + "/" + j.svc.Name
	text := fmt.Sprintf("%s-%s release rehearsal: %s The deploy goes on.", j.svc.Project, j.svc.Name, strings.Join(long, " "))
	return announce(ctx, q, now, "deploy.rehearsal_locks", j.d.ID, map[string]any{"service": j.svc.ID, "locks": long}, app.RehearsalLocks(label, j.d.ID, long, text))
}
