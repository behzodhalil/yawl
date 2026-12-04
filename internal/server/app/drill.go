package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/behzodhalil/yawl/internal/server/store"
	"github.com/behzodhalil/yawl/internal/server/store/db"
)

func DrillsOn(ctx context.Context, q *db.Queries) bool {
	v, err := q.GetSetting(ctx, "drill.enabled")
	return err != nil || v != "0"
}

func (a *App) postgres(ctx context.Context, serviceID string) (db.GetServiceRow, error) {
	svc, err := a.St.Q.GetService(ctx, serviceID)
	if err == nil && svc.Kind != "postgres" {
		err = fmt.Errorf("restore drills are for Postgres only; %s is %s", svc.Name, svc.Kind)
	}
	return svc, err
}

func (a *App) QueueDrill(ctx context.Context, serviceID, actor string) (string, error) {
	svc, err := a.postgres(ctx, serviceID)
	if err != nil {
		return "", err
	}
	var backupID string
	if b, err := a.St.Q.LatestDrillableBackup(ctx, svc.ID); err == nil {
		backupID = b.ID
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	} else if backupID, err = a.Backup(ctx, svc.ID, actor); err != nil {
		return "", err
	}
	id, now := store.NewID("drl_"), a.Now().UnixMilli()
	err = a.St.Tx(ctx, func(q *db.Queries) error {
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
		return q.SetServiceDrill(ctx, db.SetServiceDrillParams{Drill: boolInt(on), ID: svc.ID})
	})
}

func (a *App) SetDrills(ctx context.Context, on bool) error {
	return a.St.Tx(ctx, func(q *db.Queries) error {
		if on && !DrillsOn(ctx, q) {
			if err := q.SetSetting(ctx, db.SetSettingParams{Key: "drill.on_at", Value: strconv.FormatInt(a.Now().UnixMilli(), 10)}); err != nil {
				return err
			}
		}
		return q.SetSetting(ctx, db.SetSettingParams{Key: "drill.enabled", Value: strconv.FormatInt(boolInt(on), 10)})
	})
}
