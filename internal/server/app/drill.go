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
	"github.com/behzodhalil/yawl/internal/spec"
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

type DrillTarget struct {
	Svc    db.GetServiceRow
	Volume string
}

func DrillTargets(ctx context.Context, q *db.Queries) ([]DrillTarget, error) {
	if !DrillsOn(ctx, q) {
		return nil, nil
	}
	dbs, err := q.ListDatabaseServices(ctx)
	if err != nil {
		return nil, err
	}
	vols, err := q.ListVolumeServices(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, s := range dbs {
		ids = append(ids, s.ID)
	}
	for _, s := range vols {
		ids = append(ids, s.ID)
	}
	var out []DrillTarget
	for _, id := range ids {
		svc, err := q.GetService(ctx, id)
		if err != nil {
			return nil, err
		}
		if svc.Drill != 1 {
			continue
		}
		for _, v := range drillVolumes(svc) {
			out = append(out, DrillTarget{Svc: svc, Volume: v})
		}
	}
	return out, nil
}

func drillVolumes(svc db.GetServiceRow) []string {
	if spec.IsDatabase(spec.Kind(svc.Kind)) {
		return []string{""}
	}
	var out []string
	for _, v := range Volumes(svc.VolumesJson) {
		out = append(out, v.Name)
	}
	return out
}

func DrillIncident(serviceID, volume string) string {
	if volume == "" {
		return "drill:" + serviceID
	}
	return "drill:" + serviceID + ":" + volume
}

var (
	ErrDrillsOff     = errors.New("restore drills are off")
	ErrNoDrillTarget = errors.New("restore drills are for databases and backed-up volumes")
)

func CheckDrillTarget(svc db.GetServiceRow, volume string) error {
	if volume != "" && !hasVolume(svc.VolumesJson, volume) {
		return fmt.Errorf("%w; %s has no volume %s", ErrNoDrillTarget, svc.Name, volume)
	}
	if volume != "" && !svc.CurrentDeployID.Valid {
		return fmt.Errorf("%s %w", svc.Name, ErrNotDeployed)
	}
	if volume == "" && !spec.IsDatabase(spec.Kind(svc.Kind)) {
		return fmt.Errorf("%w; %s is %s", ErrNoDrillTarget, svc.Name, svc.Kind)
	}
	if on := svc.Backup == 1; volume == "" && !(spec.Service{Kind: spec.Kind(svc.Kind), Backup: &on}).BackupOn() {
		return fmt.Errorf("%w; %s has backups off", ErrNoDrillTarget, svc.Name)
	}
	return nil
}

func (a *App) QueueDrill(ctx context.Context, serviceID, volume, actor string) (string, error) {
	svc, err := a.St.Q.GetService(ctx, serviceID)
	if err != nil {
		return "", err
	}
	if err := CheckDrillTarget(svc, volume); err != nil {
		return "", err
	}
	if svc.Drill != 1 || !DrillsOn(ctx, a.St.Q) {
		return "", ErrDrillsOff
	}
	var id string
	err = a.St.Tx(ctx, func(q *db.Queries) error {
		if d, err := q.ActiveDrill(ctx, db.ActiveDrillParams{ServiceID: svc.ID, Volume: volume}); err == nil {
			id = d.ID
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var backupID string
		if b, err := q.LatestDrillableBackup(ctx, db.LatestDrillableBackupParams{ServiceID: svc.ID, Volume: volume}); err == nil {
			backupID = b.ID
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		} else if volume == "" {
			if backupID, err = a.queueBackup(ctx, q, svc.ID, actor); err != nil {
				return err
			}
		} else if backupID, err = a.queueVolumeBackup(ctx, q, svc, volume, actor); err != nil {
			return err
		}
		id = store.NewID("drl_")
		now := a.Now().UnixMilli()
		if err := q.InsertDrill(ctx, db.InsertDrillParams{ID: id, ServiceID: svc.ID, Volume: volume, BackupID: backupID, ServerID: svc.ServerID, CreatedAt: now, UpdatedAt: now}); err != nil {
			return err
		}
		body := map[string]string{"service": svc.ID, "backup": backupID}
		if volume != "" {
			body["volume"] = volume
		}
		return Event(ctx, q, now, "drill.queued", id, actor, body)
	})
	return id, err
}

func (a *App) SetServiceDrill(ctx context.Context, serviceID string, on bool) error {
	svc, err := a.St.Q.GetService(ctx, serviceID)
	if err != nil {
		return err
	}
	volumes := drillVolumes(svc)
	if len(volumes) == 0 {
		return fmt.Errorf("%w; %s is %s", ErrNoDrillTarget, svc.Name, svc.Kind)
	}
	return a.St.Tx(ctx, func(q *db.Queries) error {
		if on && svc.Drill == 0 {
			if err := q.SetSetting(ctx, db.SetSettingParams{Key: "drill.on_at." + svc.ID, Value: strconv.FormatInt(a.Now().UnixMilli(), 10)}); err != nil {
				return err
			}
		}
		if !on {
			for _, v := range volumes {
				if err := closeDrillIncidents(ctx, q, a.Now().UnixMilli(), svc.ID, v, svc.Project+"/"+svc.Env+"/"+svc.Name); err != nil {
					return err
				}
			}
		}
		return q.SetServiceDrill(ctx, db.SetServiceDrillParams{Drill: boolInt(on), ID: svc.ID})
	})
}

func closeDrillIncidents(ctx context.Context, q *db.Queries, now int64, serviceID, volume, label string) error {
	if u, _ := q.GetSetting(ctx, "watch.url"); u == "" {
		return nil
	}
	for _, incident := range []string{DrillIncident(serviceID, volume), DrillIncident(serviceID, volume) + ":failed"} {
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
			targets, err := DrillTargets(ctx, q)
			if err != nil {
				return err
			}
			for _, t := range targets {
				if err := closeDrillIncidents(ctx, q, a.Now().UnixMilli(), t.Svc.ID, t.Volume, t.Svc.Project+"/"+t.Svc.Env+"/"+t.Svc.Name); err != nil {
					return err
				}
			}
		}
		return q.SetSetting(ctx, db.SetSettingParams{Key: "drill.enabled", Value: strconv.FormatInt(boolInt(on), 10)})
	})
}

func (a *App) RPO(ctx context.Context, serviceID, volume string, now time.Time) (time.Duration, bool) {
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
		if volume != "" {
			b, err = a.St.Q.LatestOKVolumeBackup(ctx, db.LatestOKVolumeBackupParams{ServiceID: serviceID, Volume: volume})
		}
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

func (a *App) RTO(ctx context.Context, serviceID, volume string) (time.Duration, bool) {
	d, err := a.St.Q.LatestOKDrill(ctx, db.LatestOKDrillParams{ServiceID: serviceID, Volume: volume})
	if err != nil {
		return 0, false
	}
	return time.Duration(d.RestoreMs) * time.Millisecond, true
}
