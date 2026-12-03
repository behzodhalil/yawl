package workers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	drillTimeout = 2*time.Hour + 5*time.Minute
	drillStale   = 3 * time.Hour
)

func (d *Drills) Tick(ctx context.Context) error {
	if app.Adopting(ctx, d.St.Q) {
		return nil
	}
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
	queued, err := d.St.Q.QueuedDrills(ctx)
	if err != nil {
		return err
	}
	for _, r := range queued {
		if err := d.run(ctx, r, busy); err != nil {
			return err
		}
	}
	return nil
}

func (d *Drills) run(ctx context.Context, r db.Drill, busy map[string]bool) error {
	svc, err := d.St.Q.GetService(ctx, r.ServiceID)
	if err != nil {
		return err
	}
	bak, err := d.St.Q.GetBackup(ctx, r.BackupID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && bak.State == "deleted" {
		return d.finish(ctx, r, svc, "skipped", "the backup was removed before the drill ran", 0, nil)
	}
	if err != nil {
		return err
	}
	if bak.DrillKey == "" {
		server := svc.ServerID
		if s, err := d.St.Q.GetServer(ctx, svc.ServerID); err == nil {
			server = s.Name
		}
		return d.finish(ctx, r, svc, "skipped", "this backup has no drill key (made before restore drills, or by an older agent on "+server+")", 0, nil)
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
	json.Unmarshal([]byte(bak.StatsJson), &base)
	args := proto.DrillArgs{Project: svc.Project, Env: svc.Env, Name: svc.Name, Version: int(svc.Version), Storage: storage,
		Key: bak.ObjectKey, SHA256: bak.Sha256, DrillKey: bak.DrillKey}
	if base != nil {
		args.DBSizeBytes = base.SizeBytes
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
	state, cause := judge(base, data.Rows)
	return d.finish(ctx, r, svc, state, cause, data.RestoreMs, data.Rows)
}

func judge(base *proto.DBStats, rows map[string]int64) (state, cause string) {
	if base == nil {
		return "ok", ""
	}
	for _, table := range slices.Sorted(maps.Keys(base.Tables)) {
		got, ok := rows[table]
		if !ok {
			return "failed", table + " is missing"
		}
		if want := base.Tables[table]; want > 0 && got == 0 {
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
	failedKey := "drill:" + svc.ID + ":failed"
	return d.St.Tx(ctx, func(q *db.Queries) error {
		if err := q.FinishDrill(ctx, db.FinishDrillParams{State: state, Cause: cause, RestoreMs: restoreMs, TablesJson: tables,
			FinishedAt: sql.NullInt64{Int64: now, Valid: true}, UpdatedAt: now, ID: r.ID}); err != nil {
			return err
		}
		body := map[string]any{"service": svc.ID, "backup": r.BackupID, "cause": cause}
		switch state {
		case "skipped":
			return app.Event(ctx, q, now, "drill.skipped", r.ID, "system", body)
		case "failed":
			return announceIncident(ctx, q, now, "drill.failed", r.ID, body,
				app.DrillFailed(label, cause, fmt.Sprintf("%s restore drill failed: %s", svc.Name, cause)), failedKey, "open", label, false)
		}
		if err := app.Event(ctx, q, now, "drill.ok", r.ID, "system", map[string]any{"service": svc.ID, "backup": r.BackupID, "restore_ms": restoreMs, "tables": len(rows)}); err != nil {
			return err
		}
		if err := announceIncident(ctx, q, now, "drill.recovered", r.ID, nil, app.DrillOK(label, svc.Name+" restore drill passed again."),
			failedKey, "close", label, true); err != nil {
			return err
		}
		return announceIncident(ctx, q, now, "drill.recovered", r.ID, nil, notify.Message{}, "drill:"+svc.ID, "close", label, true)
	})
}
