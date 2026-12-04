package app

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/behzodhalil/yawl/internal/server/store"
	"github.com/behzodhalil/yawl/internal/server/store/db"
)

func drillApp(t *testing.T) (*store.Store, *App, *time.Time) {
	t.Helper()
	st, _ := seed(t)
	ctx := context.Background()
	st.Q.UpsertService(ctx, db.UpsertServiceParams{ID: "svc_db", EnvironmentID: "env_1", Name: "acme-db", Kind: "postgres", Version: 17, BackupAt: "03:00", CreatedAt: 1, UpdatedAt: 1})
	st.Q.UpsertEnvVar(ctx, db.UpsertEnvVarParams{ID: "v", EnvironmentID: "env_1", ServiceID: "svc_db", Key: "URL", AgentBox: "u", RecoveryBox: "r"})
	now := time.UnixMilli(at("2026-10-24 03:00"))
	a := New(st)
	a.Now = func() time.Time { return now }
	return st, a, &now
}

func TestQueueDrill(t *testing.T) {
	st, a, _ := drillApp(t)
	ctx := context.Background()
	id, err := a.QueueDrill(ctx, "svc_db", "owner")
	if err != nil {
		t.Fatal(err)
	}
	backups, _ := st.Q.ListBackups(ctx, "svc_db")
	d, _ := st.Q.GetDrill(ctx, id)
	if len(backups) != 1 || backups[0].State != "queued" || d.BackupID != backups[0].ID || d.State != "queued" || d.ServerID != "srv_1" {
		t.Fatalf("backups %+v drill %+v", backups, d)
	}

	again, err := a.QueueDrill(ctx, "svc_db", "owner")
	if backups, _ := st.Q.ListBackups(ctx, "svc_db"); err != nil || again != id || len(backups) != 1 {
		t.Fatalf("second run-now: id %q want %q, %d backups, %v", again, id, len(backups), err)
	}
	st.DB.Exec(`UPDATE drills SET state = 'running' WHERE id = ?`, id)
	if again, _ := a.QueueDrill(ctx, "svc_db", "owner"); again != id {
		t.Fatalf("run-now while running: %q want %q", again, id)
	}
	st.Q.FinishDrill(ctx, db.FinishDrillParams{State: "ok", UpdatedAt: 1, ID: id})

	st.Q.InsertBackup(ctx, db.InsertBackupParams{ID: "bak_keyed", ServiceID: "svc_db", ObjectKey: "k", CreatedAt: 1, UpdatedAt: 1})
	st.Q.FinishBackup(ctx, db.FinishBackupParams{State: "ok", UpdatedAt: 1, ID: "bak_keyed"})
	st.Q.SetBackupDrill(ctx, db.SetBackupDrillParams{DrillKey: "ab12", ID: "bak_keyed"})
	id, err = a.QueueDrill(ctx, "svc_db", "owner")
	if err != nil {
		t.Fatal(err)
	}
	backups, _ = st.Q.ListBackups(ctx, "svc_db")
	if d, _ := st.Q.GetDrill(ctx, id); d.BackupID != "bak_keyed" || len(backups) != 2 {
		t.Fatalf("drill %+v backups %d", d, len(backups))
	}

	if _, err := a.QueueDrill(ctx, "svc_1", "owner"); err == nil || err.Error() != "restore drills are for Postgres only; api is web" {
		t.Fatalf("web service: %v", err)
	}
}

func TestDrillSwitchesStampOnAt(t *testing.T) {
	st, a, now := drillApp(t)
	ctx := context.Background()
	setting := func(k string) string { v, _ := st.Q.GetSetting(ctx, k); return v }
	stamp, released := strconv.FormatInt(now.UnixMilli(), 10), setting("drill.on_at")

	if err := a.SetDrills(ctx, true); err != nil || released == "" || setting("drill.on_at") != released || !DrillsOn(ctx, st.Q) {
		t.Fatalf("on while on: %v %q", err, setting("drill.on_at"))
	}
	a.SetDrills(ctx, false)
	if DrillsOn(ctx, st.Q) {
		t.Fatal("still on")
	}
	a.SetDrills(ctx, true)
	if !DrillsOn(ctx, st.Q) || setting("drill.on_at") != stamp {
		t.Fatalf("on_at %q, want %s", setting("drill.on_at"), stamp)
	}

	if err := a.SetServiceDrill(ctx, "svc_db", false); err != nil {
		t.Fatal(err)
	}
	if svc, _ := st.Q.GetService(ctx, "svc_db"); svc.Drill != 0 || setting("drill.on_at.svc_db") != "" {
		t.Fatalf("drill %d on_at %q", svc.Drill, setting("drill.on_at.svc_db"))
	}
	*now = now.Add(time.Hour)
	a.SetServiceDrill(ctx, "svc_db", true)
	if svc, _ := st.Q.GetService(ctx, "svc_db"); svc.Drill != 1 || setting("drill.on_at.svc_db") != strconv.FormatInt(now.UnixMilli(), 10) {
		t.Fatalf("drill %d on_at %q", svc.Drill, setting("drill.on_at.svc_db"))
	}
	if err := a.SetServiceDrill(ctx, "svc_1", true); err == nil {
		t.Fatal("a web service took a drill switch")
	}
}

func TestQueueDrillRefusesWhenOff(t *testing.T) {
	st, a, _ := drillApp(t)
	ctx := context.Background()
	a.SetServiceDrill(ctx, "svc_db", false)
	if _, err := a.QueueDrill(ctx, "svc_db", "owner"); err == nil || err.Error() != "restore drills are off" {
		t.Fatalf("service off: %v", err)
	}
	a.SetServiceDrill(ctx, "svc_db", true)
	a.SetDrills(ctx, false)
	if _, err := a.QueueDrill(ctx, "svc_db", "owner"); err == nil || err.Error() != "restore drills are off" {
		t.Fatalf("global off: %v", err)
	}
	if backups, _ := st.Q.ListBackups(ctx, "svc_db"); len(backups) != 0 {
		t.Fatalf("queued a backup while off: %+v", backups)
	}
}

func drillCloses(t *testing.T, st *store.Store) map[string]bool {
	t.Helper()
	rows, _ := st.Q.ListOutbox(context.Background())
	out := map[string]bool{}
	for _, r := range rows {
		if r.Action == "close" && r.Quiet == 1 {
			out[r.Incident] = true
		}
	}
	return out
}

func TestSwitchingOffClosesDrillIncidents(t *testing.T) {
	for name, off := range map[string]func(*App) error{
		"service": func(a *App) error { return a.SetServiceDrill(context.Background(), "svc_db", false) },
		"global":  func(a *App) error { return a.SetDrills(context.Background(), false) },
	} {
		st, a, _ := drillApp(t)
		st.Q.SetSetting(context.Background(), db.SetSettingParams{Key: "watch.url", Value: "https://w.example"})
		if err := off(a); err != nil {
			t.Fatal(err)
		}
		closes := drillCloses(t, st)
		if !closes["drill:svc_db"] || !closes["drill:svc_db:failed"] || closes["drill:svc_1"] {
			t.Fatalf("%s: closes %v", name, closes)
		}
	}
}

func finishedBackup(t *testing.T, st *store.Store, id string, finishedAt int64) {
	t.Helper()
	ctx := context.Background()
	st.Q.InsertBackup(ctx, db.InsertBackupParams{ID: id, ServiceID: "svc_db", ObjectKey: id, CreatedAt: finishedAt, UpdatedAt: 1})
	st.Q.FinishBackup(ctx, db.FinishBackupParams{State: "ok", FinishedAt: sql.NullInt64{Int64: finishedAt, Valid: true}, UpdatedAt: 1, ID: id})
}

func TestRPOFromShippedWAL(t *testing.T) {
	st, a, now := drillApp(t)
	ctx := context.Background()
	st.DB.ExecContext(ctx, `UPDATE services SET pitr = 1 WHERE id = 'svc_db'`)
	st.Q.InsertBaseBackup(ctx, db.InsertBaseBackupParams{ID: "bak_base", ServiceID: "svc_db", ObjectKey: "base", CreatedAt: 1, UpdatedAt: 1})
	st.Q.FinishBackup(ctx, db.FinishBackupParams{State: "ok", FinishedAt: sql.NullInt64{Int64: 1, Valid: true}, UpdatedAt: 1, ID: "bak_base"})
	shipped := now.Add(-90*time.Second + walSlack).UnixMilli()
	st.Q.SetSetting(ctx, db.SetSettingParams{Key: "pitr.shipped.svc_db", Value: strconv.FormatInt(shipped, 10)})
	if got, ok := a.RPO(ctx, "svc_db", *now); !ok || got != 90*time.Second {
		t.Fatalf("rpo %v %v", got, ok)
	}
}

func TestRPOFromNewestDump(t *testing.T) {
	st, a, now := drillApp(t)
	ctx := context.Background()
	if _, ok := a.RPO(ctx, "svc_db", *now); ok {
		t.Fatal("no backup must be unknown")
	}
	finishedBackup(t, st, "bak_old", now.Add(-30*time.Hour).UnixMilli())
	finishedBackup(t, st, "bak_new", now.Add(-5*time.Hour).UnixMilli())
	if got, ok := a.RPO(ctx, "svc_db", *now); !ok || got != 5*time.Hour {
		t.Fatalf("rpo %v %v", got, ok)
	}
	if got, _ := a.RPO(ctx, "svc_db", now.Add(-10*time.Hour)); got != 0 {
		t.Fatalf("future dump must clamp to 0, got %v", got)
	}
	st.DB.ExecContext(ctx, `UPDATE services SET pitr = 1 WHERE id = 'svc_db'`)
	if got, ok := a.RPO(ctx, "svc_db", *now); !ok || got != 5*time.Hour {
		t.Fatalf("pitr without shipped WAL falls back to the dump: %v %v", got, ok)
	}
}

func TestRTOFromNewestOKDrill(t *testing.T) {
	st, a, now := drillApp(t)
	ctx := context.Background()
	if _, ok := a.RTO(ctx, "svc_db"); ok {
		t.Fatal("no drill must be unknown")
	}
	drill := func(id, state string, ms, created int64) {
		st.Q.InsertDrill(ctx, db.InsertDrillParams{ID: id, ServiceID: "svc_db", BackupID: "b", ServerID: "srv_1", CreatedAt: created, UpdatedAt: created})
		st.Q.FinishDrill(ctx, db.FinishDrillParams{State: state, RestoreMs: ms, TablesJson: "[]", UpdatedAt: created, ID: id})
	}
	drill("drl_failed", "failed", 999, now.UnixMilli())
	if _, ok := a.RTO(ctx, "svc_db"); ok {
		t.Fatal("only failed drills must be unknown")
	}
	drill("drl_old", "ok", 4000, 10)
	drill("drl_new", "ok", 7000, 20)
	if got, ok := a.RTO(ctx, "svc_db"); !ok || got != 7*time.Second {
		t.Fatalf("rto %v %v", got, ok)
	}
}

func TestDrillsOnOnlyDefaultsOnForNoRow(t *testing.T) {
	st, _, _ := drillApp(t)
	ctx := context.Background()
	if !DrillsOn(ctx, st.Q) {
		t.Fatal("off with no setting")
	}
	if err := st.Q.SetSetting(ctx, db.SetSettingParams{Key: "drill.enabled", Value: "0"}); err != nil {
		t.Fatal(err)
	}
	if DrillsOn(ctx, st.Q) {
		t.Fatal("on while switched off")
	}
	if _, err := st.DB.Exec(`ALTER TABLE settings RENAME TO settings_gone`); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	if DrillsOn(ctx, st.Q) {
		t.Fatal("on when the setting cannot be read")
	}
	if !strings.Contains(logs.String(), "drill switch not read") {
		t.Fatalf("%s", logs.String())
	}
}
