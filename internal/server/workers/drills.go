package workers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/behzodhalil/yawl/internal/proto"
	"github.com/behzodhalil/yawl/internal/server/app"
	"github.com/behzodhalil/yawl/internal/server/notify"
	"github.com/behzodhalil/yawl/internal/server/store"
	"github.com/behzodhalil/yawl/internal/server/store/db"
	"github.com/behzodhalil/yawl/internal/server/vault"
)

type Drills struct {
	St  *store.Store
	GW  Sender
	V   *vault.Vault
	Now func() time.Time

	last time.Time
}

const (
	drillTimeout     = 2*time.Hour + 5*time.Minute
	drillStale       = 3 * time.Hour
	drillAfterBackup = 60 * time.Minute
	drillMissedAfter = 8 * 24 * time.Hour
	drillKeep        = 90 * 24 * time.Hour
)

func (d *Drills) Tick(ctx context.Context) error {
	if app.Adopting(ctx, d.St.Q) {
		return nil
	}
	now, last := d.Now(), d.last
	d.last = now
	running, err := d.St.Q.RunningDrills(ctx)
	if err != nil {
		return err
	}
	busy := map[string]bool{}
	for _, r := range running {
		if !r.StartedAt.Valid || d.Now().Sub(time.UnixMilli(r.StartedAt.Int64)) <= drillStale {
			busy[r.ServerID] = true
			continue
		}
		svc, err := d.St.Q.GetService(ctx, r.ServiceID)
		if err != nil {
			return err
		}
		if err := d.finish(ctx, r, svc, "failed", "the agent did not finish this drill (server restarted or agent lost)", 0, nil); err != nil {
			return err
		}
	}
	targets, err := app.DrillTargets(ctx, d.St.Q)
	if err != nil {
		return err
	}
	if err := d.schedule(ctx, targets, now, last); err != nil {
		return err
	}
	queued, err := d.St.Q.QueuedDrills(ctx)
	if err != nil {
		return err
	}
	for _, r := range queued {
		if err := d.run(ctx, r, busy); err != nil {
			return err
		}
	}
	for _, t := range targets {
		if err := d.checkMissed(ctx, t, d.Now()); err != nil {
			return err
		}
	}
	return d.St.Q.DeleteDrillsBefore(ctx, d.Now().Add(-drillKeep).UnixMilli())
}

func drillDueAt(now, last time.Time, backupAt string) (time.Time, bool) {
	if !last.IsZero() {
		last = last.Add(-drillAfterBackup)
	}
	due, ok := dueAt(now.Add(-drillAfterBackup), last, backupAt)
	return due.Add(drillAfterBackup), ok
}

func (d *Drills) schedule(ctx context.Context, targets []app.DrillTarget, now, last time.Time) error {
	a := app.New(d.St)
	a.Now = d.Now
	for _, t := range targets {
		svc := t.Svc
		due, ok := drillDueAt(now, last, svc.BackupAt)
		if !ok {
			continue
		}
		if n, err := d.St.Q.DrillsSince(ctx, db.DrillsSinceParams{ServiceID: svc.ID, Volume: t.Volume, CreatedAt: due.UnixMilli()}); err != nil || n > 0 {
			continue
		}
		_, err := d.St.Q.LatestDrillableBackup(ctx, db.LatestDrillableBackupParams{ServiceID: svc.ID, Volume: t.Volume})
		if err == nil {
			if _, err := a.QueueDrill(ctx, svc.ID, t.Volume, "schedule"); err != nil {
				slog.Warn("drill not queued", "service", svc.ID, "volume", t.Volume, "err", err)
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		ms := now.UnixMilli()
		r := db.Drill{ID: store.NewID("drl_"), ServiceID: svc.ID, Volume: t.Volume, ServerID: svc.ServerID}
		if err := d.St.Q.InsertDrill(ctx, db.InsertDrillParams{ID: r.ID, ServiceID: svc.ID, Volume: t.Volume, ServerID: svc.ServerID, CreatedAt: ms, UpdatedAt: ms}); err != nil {
			return err
		}
		if err := d.finish(ctx, r, svc, "skipped", "no backup has a drill key yet; it comes with the next backup (update the agent on "+d.serverName(ctx, svc)+" if this lasts)", 0, nil); err != nil {
			return err
		}
	}
	return nil
}

func (d *Drills) serverName(ctx context.Context, svc db.GetServiceRow) string {
	if s, err := d.St.Q.GetServer(ctx, svc.ServerID); err == nil {
		return s.Name
	}
	return svc.ServerID
}

func (d *Drills) checkMissed(ctx context.Context, target app.DrillTarget, now time.Time) error {
	svc := target.Svc
	first, err := d.St.Q.FirstBackupAt(ctx, db.FirstBackupAtParams{ServiceID: svc.ID, Volume: target.Volume})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	since, last, okAt := max(svc.CreatedAt, first), "never", int64(0)
	for _, k := range []string{"drill.on_at", "drill.on_at." + svc.ID} {
		if v, err := d.St.Q.GetSetting(ctx, k); err == nil {
			if t, _ := strconv.ParseInt(v, 10, 64); t > since {
				since = t
			}
		}
	}
	if now.Sub(time.UnixMilli(since)) < drillMissedAfter {
		return nil
	}
	if ok, err := d.St.Q.LatestOKDrill(ctx, db.LatestOKDrillParams{ServiceID: svc.ID, Volume: target.Volume}); err == nil {
		t := ok.CreatedAt
		if ok.FinishedAt.Valid {
			t = ok.FinishedAt.Int64
		}
		if now.Sub(time.UnixMilli(t)) < drillMissedAfter {
			return nil
		}
		since, last, okAt = max(since, t), time.UnixMilli(t).UTC().Format("2006-01-02 15:04")+" UTC", t
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	subject := svc.ID
	if target.Volume != "" {
		subject += ":" + target.Volume
	}
	if n, err := d.St.Q.CountEventsFor(ctx, db.CountEventsForParams{Kind: "drill.missed", SubjectID: subject, CreatedAt: since}); err != nil || n > 0 {
		return err
	}
	limit := fmt.Sprintf("%d days", drillMissedAfter/(24*time.Hour))
	text := fmt.Sprintf("%s: no restore drill has passed in %s (last: %s).", backupName(svc.Name, target.Volume), limit, last)
	label := svc.Project + "/" + svc.Env + "/" + svc.Name
	return d.St.Tx(ctx, func(q *db.Queries) error {
		return announceIncident(ctx, q, now.UnixMilli(), "drill.missed", subject, map[string]string{"last": last},
			app.DrillMissed(label, target.Volume, limit, app.LastGood(okAt), text), app.DrillIncident(svc.ID, target.Volume), "open", label, false)
	})
}

func (d *Drills) run(ctx context.Context, r db.Drill, busy map[string]bool) error {
	svc, err := d.St.Q.GetService(ctx, r.ServiceID)
	if err != nil {
		slog.Warn("queued drill skipped this tick: service not read", "drill", r.ID, "service", r.ServiceID, "err", err)
		return nil
	}
	if svc.Drill != 1 || !app.DrillsOn(ctx, d.St.Q) {
		return d.finish(ctx, r, svc, "skipped", "restore drills are off", 0, nil)
	}
	bak, err := d.St.Q.GetBackup(ctx, r.BackupID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && bak.State == "deleted" {
		return d.finish(ctx, r, svc, "skipped", "the backup was removed before the drill ran", 0, nil)
	}
	if err != nil {
		return err
	}
	switch bak.State {
	case "queued", "running":
		return nil
	case "failed":
		return d.finish(ctx, r, svc, "skipped", "the backup it waited for failed: "+bak.Cause, 0, nil)
	}
	if bak.DrillKey == "" {
		return d.finish(ctx, r, svc, "skipped", "this backup has no drill key (made before restore drills, or by an older agent on "+d.serverName(ctx, svc)+")", 0, nil)
	}
	if c, ok := d.GW.(interface{ Connected(string) bool }); ok && !c.Connected(svc.ServerID) {
		return nil
	}
	if busy[svc.ServerID] {
		return nil
	}
	storage, err := storageFrom(ctx, d.St.Q, d.V)
	if err != nil {
		return d.finish(ctx, r, svc, "failed", err.Error(), 0, nil)
	}
	var base *proto.DBStats
	if bak.StatsJson != "" {
		if err := json.Unmarshal([]byte(bak.StatsJson), &base); err != nil {
			slog.Warn("backup stats unreadable; drill runs without a baseline", "backup", bak.ID, "err", err)
			base = nil
		}
	}
	args := proto.DrillArgs{Kind: svc.Kind, Volume: r.Volume, Project: svc.Project, Env: svc.Env, Name: svc.Name, Version: int(svc.Version), Storage: storage,
		Key: bak.ObjectKey, SHA256: bak.Sha256, DrillKey: bak.DrillKey, RolesSHA256: bak.RolesSha256}
	if base != nil {
		args.DBSizeBytes = base.SizeBytes
		args.UsedMemoryBytes = base.UsedMemory
	}
	cmd, err := proto.NewCommand("drill:"+r.ID, proto.CmdDrill, args)
	if err != nil {
		return err
	}
	now := d.Now().UnixMilli()
	if err := d.St.Q.StartDrill(ctx, db.StartDrillParams{StartedAt: sql.NullInt64{Int64: now, Valid: true}, UpdatedAt: now, ID: r.ID}); err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, drillTimeout)
	defer cancel()
	res, err := d.GW.Send(cctx, svc.ServerID, cmd)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return d.finish(ctx, r, svc, "failed", "the agent did not answer: "+err.Error(), 0, nil)
	}
	if !res.OK {
		return d.finish(ctx, r, svc, "failed", res.Cause, 0, nil)
	}
	var data proto.DrillData
	if err := json.Unmarshal(res.Data, &data); err != nil {
		return d.finish(ctx, r, svc, "failed", "the agent's answer could not be read", 0, nil)
	}
	if data.Skipped != "" {
		return d.finish(ctx, r, svc, "skipped", data.Skipped, 0, nil)
	}
	state, cause := judge(r.Volume, base, data.Rows)
	return d.finish(ctx, r, svc, state, cause, data.RestoreMs, data.Rows)
}

func judge(volume string, base *proto.DBStats, rows map[string]int64) (state, cause string) {
	if base == nil {
		return "ok", ""
	}
	for _, table := range slices.Sorted(maps.Keys(base.Tables)) {
		got, ok := rows[table]
		if !ok {
			return "failed", table + " is missing"
		}
		want := base.Tables[table]
		if volume != "" && got != want {
			return "failed", fmt.Sprintf("%s: %d restored, %d at backup", table, got, want)
		}
		if want > 0 && got == 0 {
			return "failed", fmt.Sprintf("%s came back empty (about %d rows at backup)", table, want)
		}
	}
	return "ok", ""
}

func (d *Drills) finish(ctx context.Context, r db.Drill, svc db.GetServiceRow, state, cause string, restoreMs int64, rows map[string]int64) error {
	tables := ""
	if rows != nil {
		b, _ := json.Marshal(rows)
		tables = string(b)
	}
	now := d.Now().UnixMilli()
	label := svc.Project + "/" + svc.Env + "/" + svc.Name
	name := backupName(svc.Name, r.Volume)
	failedKey := app.DrillIncident(svc.ID, r.Volume) + ":failed"
	return d.St.Tx(ctx, func(q *db.Queries) error {
		if err := q.FinishDrill(ctx, db.FinishDrillParams{State: state, Cause: cause, RestoreMs: restoreMs, TablesJson: tables,
			FinishedAt: sql.NullInt64{Int64: now, Valid: true}, UpdatedAt: now, ID: r.ID}); err != nil {
			return err
		}
		body := map[string]any{"service": svc.ID, "backup": r.BackupID, "cause": cause}
		okBody := map[string]any{"service": svc.ID, "backup": r.BackupID, "restore_ms": restoreMs, "tables": len(rows)}
		if r.Volume != "" {
			body["volume"], okBody["volume"] = r.Volume, r.Volume
		}
		switch state {
		case "skipped":
			return app.Event(ctx, q, now, "drill.skipped", r.ID, "system", body)
		case "failed":
			return announceIncident(ctx, q, now, "drill.failed", r.ID, body,
				app.DrillFailed(label, r.Volume, cause, fmt.Sprintf("%s restore drill failed: %s", name, cause)), failedKey, "open", label, false)
		}
		if err := app.Event(ctx, q, now, "drill.ok", r.ID, "system", okBody); err != nil {
			return err
		}
		if err := announceIncident(ctx, q, now, "drill.recovered", r.ID, nil, app.DrillOK(label, r.Volume, name+" restore drill passed again."),
			failedKey, "close", label, true); err != nil {
			return err
		}
		return announceIncident(ctx, q, now, "drill.recovered", r.ID, nil, notify.Message{}, app.DrillIncident(svc.ID, r.Volume), "close", label, true)
	})
}
