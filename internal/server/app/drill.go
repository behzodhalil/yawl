package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/behzodhalil/yawl/internal/server/store"
	"github.com/behzodhalil/yawl/internal/server/store/db"
)

func DrillsOn(ctx context.Context, q *db.Queries) bool {
	v, err := q.GetSetting(ctx, "drill.enabled")
	if errors.Is(err, sql.ErrNoRows) {
		return true
	}
	if err != nil {
		slog.Warn("drill switch not read; drills count as off for now", "err", err)
		return false
	}
	return v != "0"
}

func DrilledDatabases(ctx context.Context, q *db.Queries) ([]db.GetServiceRow, error) {
	if !DrillsOn(ctx, q) {
		return nil, nil
	}
	dbs, err := q.ListDatabaseServices(ctx)
	if err != nil {
		return nil, err
	}
	var out []db.GetServiceRow
	for _, s := range dbs {
		if s.Kind != "postgres" {
			continue
		}
		svc, err := q.GetService(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		if svc.Drill == 1 {
			out = append(out, svc)
		}
	}
	return out, nil
}

var (
	ErrDrillsOff          = errors.New("restore drills are off")
	ErrDrillsPostgresOnly = errors.New("restore drills are for Postgres only")
)

func (a *App) postgres(ctx context.Context, serviceID string) (db.GetServiceRow, error) {
	svc, err := a.St.Q.GetService(ctx, serviceID)
	if err == nil && svc.Kind != "postgres" {
		err = fmt.Errorf("%w; %s is %s", ErrDrillsPostgresOnly, svc.Name, svc.Kind)
	}
	return svc, err
}

func (a *App) QueueDrill(ctx context.Context, serviceID, actor string) (string, error) {
	svc, err := a.postgres(ctx, serviceID)
	if err != nil {
		return "", err
	}
	if svc.Drill != 1 || !DrillsOn(ctx, a.St.Q) {
		return "", ErrDrillsOff
	}
	var id string
	err = a.St.Tx(ctx, func(q *db.Queries) error {
		if d, err := q.ActiveDrill(ctx, svc.ID); err == nil {
			id = d.ID
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var backupID string
		if b, err := q.LatestDrillableBackup(ctx, svc.ID); err == nil {
			backupID = b.ID
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		} else if backupID, err = a.queueBackup(ctx, q, svc.ID, actor); err != nil {
			return err
		}
		id = store.NewID("drl_")
		now := a.Now().UnixMilli()
		if err := q.InsertDrill(ctx, db.InsertDrillParams{ID: id, ServiceID: svc.ID, BackupID: backupID, ServerID: svc.ServerID, CreatedAt: now, UpdatedAt: now}); err != nil {
			return err
		}
		return Event(ctx, q, now, "drill.queued", id, actor, map[string]string{"service": svc.ID, "backup": backupID})
	})
	return id, err
}

func (a *App) SetServiceDrill(ctx context.Context, serviceID string, on bool) error {
	svc, err := a.postgres(ctx, serviceID)
	if err != nil {
		return err
	}
	return a.St.Tx(ctx, func(q *db.Queries) error {
		if on && svc.Drill == 0 {
			if err := q.SetSetting(ctx, db.SetSettingParams{Key: "drill.on_at." + svc.ID, Value: strconv.FormatInt(a.Now().UnixMilli(), 10)}); err != nil {
				return err
			}
		}
		if !on {
			if err := closeDrillIncidents(ctx, q, a.Now().UnixMilli(), svc.ID, svc.Project+"/"+svc.Env+"/"+svc.Name); err != nil {
				return err
			}
		}
		return q.SetServiceDrill(ctx, db.SetServiceDrillParams{Drill: boolInt(on), ID: svc.ID})
	})
}

func closeDrillIncidents(ctx context.Context, q *db.Queries, now int64, serviceID, label string) error {
	if u, _ := q.GetSetting(ctx, "watch.url"); u == "" {
		return nil
	}
	for _, incident := range []string{"drill:" + serviceID, "drill:" + serviceID + ":failed"} {
		evID := store.NewID("evt_")
		if err := q.InsertEvent(ctx, db.InsertEventParams{ID: evID, Kind: "drill.off", SubjectID: serviceID, Actor: "system", BodyJson: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
			return err
		}
		if err := q.InsertOutbox(ctx, db.InsertOutboxParams{ID: store.NewID("obx_"), EventID: evID, Channel: "telegram", NextAttemptAt: now,
			Incident: incident, Action: "close", Quiet: 1, Label: label, CreatedAt: now, UpdatedAt: now}); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) SetDrills(ctx context.Context, on bool) error {
	return a.St.Tx(ctx, func(q *db.Queries) error {
		if on && !DrillsOn(ctx, q) {
			if err := q.SetSetting(ctx, db.SetSettingParams{Key: "drill.on_at", Value: strconv.FormatInt(a.Now().UnixMilli(), 10)}); err != nil {
				return err
			}
		}
		if !on {
			dbs, err := q.ListBackupCandidates(ctx)
			if err != nil {
				return err
			}
			for _, s := range dbs {
				if s.Kind != "postgres" {
					continue
				}
				if err := closeDrillIncidents(ctx, q, a.Now().UnixMilli(), s.ID, s.Project+"/"+s.Env+"/"+s.Name); err != nil {
					return err
				}
			}
		}
		return q.SetSetting(ctx, db.SetSettingParams{Key: "drill.enabled", Value: strconv.FormatInt(boolInt(on), 10)})
	})
}

func (a *App) RPO(ctx context.Context, serviceID string, now time.Time) (time.Duration, bool) {
	svc, err := a.St.Q.GetService(ctx, serviceID)
	if err != nil {
		return 0, false
	}
	at := int64(0)
	if svc.Pitr == 1 {
		if _, to, _, err := a.PITRWindow(ctx, serviceID); err == nil {
			at = to
		}
	}
	if at == 0 {
		b, err := a.St.Q.LatestOKBackup(ctx, serviceID)
		if err != nil {
			return 0, false
		}
		at = b.CreatedAt
		if b.FinishedAt.Valid {
			at = b.FinishedAt.Int64
		}
	}
	return max(now.Sub(time.UnixMilli(at)), 0), true
}

func (a *App) RTO(ctx context.Context, serviceID string) (time.Duration, bool) {
	d, err := a.St.Q.LatestOKDrill(ctx, serviceID)
	if err != nil {
		return 0, false
	}
	return time.Duration(d.RestoreMs) * time.Millisecond, true
}
