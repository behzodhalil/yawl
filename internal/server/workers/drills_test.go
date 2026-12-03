package workers

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/behzodhalil/yawl/internal/proto"
	"github.com/behzodhalil/yawl/internal/server/store"
	"github.com/behzodhalil/yawl/internal/server/store/db"
)

type drillAgent struct {
	fakeSender
	down map[string]bool
	data proto.DrillData
}

func (a *drillAgent) Connected(id string) bool { return !a.down[id] }

func (a *drillAgent) Send(ctx context.Context, id string, c proto.Command) (proto.Result, error) {
	if c.Name != proto.CmdDrill {
		return a.fakeSender.Send(ctx, id, c)
	}
	a.sent, a.to = append(a.sent, c), append(a.to, id)
	if cause, ok := a.fail[c.Name]; ok {
		return proto.Result{Key: c.Key, Cause: cause}, nil
	}
	b, _ := json.Marshal(a.data)
	return proto.Result{Key: c.Key, OK: true, Data: b}, nil
}

func drillWorld(t *testing.T) (*Drills, *store.Store, *drillAgent, *clock) {
	b, st, _, c := backupWorld(t, true)
	c.t = utc("2026-10-24 04:00")
	gw := &drillAgent{data: proto.DrillData{RestoreMs: 4200, Rows: map[string]int64{"public.t": 3}}}
	return &Drills{St: st, GW: gw, V: b.V, Now: c.now}, st, gw, c
}

func drillableBackup(t *testing.T, st *store.Store, service, id string, at int64) {
	t.Helper()
	ctx := context.Background()
	if err := st.Q.InsertBackup(ctx, db.InsertBackupParams{ID: id, ServiceID: service, ObjectKey: "yawl/acme/" + id + ".dump.age", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	st.Q.FinishBackup(ctx, db.FinishBackupParams{State: "ok", Size: 1234, Sha256: "abc123", UpdatedAt: at, ID: id})
	st.Q.SetBackupDrill(ctx, db.SetBackupDrillParams{DrillKey: "ab12cd34", StatsJson: `{"size":9000,"tables":{"public.t":3}}`, ID: id})
}

func queueDrill(t *testing.T, st *store.Store, id, service, backup, server string) {
	t.Helper()
	if err := st.Q.InsertDrill(context.Background(), db.InsertDrillParams{ID: id, ServiceID: service, BackupID: backup, ServerID: server, CreatedAt: 1, UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
}

func drillRow(t *testing.T, st *store.Store, id string) db.Drill {
	t.Helper()
	r, err := st.Q.GetDrill(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func events(st *store.Store, kind string) int {
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, kind).Scan(&n)
	return n
}

func TestJudge(t *testing.T) {
	order, dotted := `public."Order"`, `public."a.b"`
	for _, c := range []struct {
		name         string
		base         *proto.DBStats
		rows         map[string]int64
		state, cause string
	}{
		{"no baseline", nil, map[string]int64{"public.a": 0}, "ok", ""},
		{"fresh database", &proto.DBStats{Tables: map[string]int64{}}, map[string]int64{}, "ok", ""},
		{"never analysed", &proto.DBStats{Tables: map[string]int64{"public.a": -1}}, map[string]int64{"public.a": 0}, "ok", ""},
		{"came back empty", &proto.DBStats{Tables: map[string]int64{"public.a": 5}}, map[string]int64{"public.a": 0}, "failed", "public.a came back empty (about 5 rows at backup)"},
		{"upper case and dots", &proto.DBStats{Tables: map[string]int64{order: 7, dotted: 2, "public.Order": 1, "public.a.b": 4}},
			map[string]int64{order: 7, dotted: 2, "public.Order": 1, "public.a.b": 3}, "ok", ""},
		{"missing", &proto.DBStats{Tables: map[string]int64{"public.a": 5, "public.b": 1}}, map[string]int64{"public.a": 5}, "failed", "public.b is missing"},
	} {
		if state, cause := judge(c.base, c.rows); state != c.state || cause != c.cause {
			t.Errorf("%s: %q %q, want %q %q", c.name, state, cause, c.state, c.cause)
		}
	}
}

func TestDrillRunsQueuedOnConnectedServer(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	if err := d.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(gw.sent) != 1 || gw.sent[0].Name != proto.CmdDrill || gw.to[0] != "srv_1" {
		t.Fatalf("sent %v to %v", gw.names(), gw.to)
	}
	var a proto.DrillArgs
	json.Unmarshal(gw.sent[0].Args, &a)
	if a.Project != "acme" || a.Env != "production" || a.Name != "acme-db" || a.Version != 17 || a.Key != "yawl/acme/bak_1.dump.age" ||
		a.SHA256 != "abc123" || a.DrillKey != "ab12cd34" || a.DBSizeBytes != 9000 || a.Storage.Bucket != "acme-backups" {
		t.Fatalf("args %+v", a)
	}
	r := drillRow(t, st, "drl_1")
	if r.State != "ok" || r.Cause != "" || r.RestoreMs != 4200 || r.TablesJson != `{"public.t":3}` || !r.StartedAt.Valid || !r.FinishedAt.Valid {
		t.Fatalf("row %+v", r)
	}
	if events(st, "drill.ok") != 1 {
		t.Fatal("no drill.ok event")
	}
}

func TestDrillWaitsForOfflineAgent(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	gw.down = map[string]bool{"srv_1": true}
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	d.Tick(context.Background())
	if r := drillRow(t, st, "drl_1"); r.State != "queued" || len(gw.sent) != 0 {
		t.Fatalf("row %+v sent %v", r, gw.names())
	}
	gw.down = nil
	d.Tick(context.Background())
	if r := drillRow(t, st, "drl_1"); r.State != "ok" {
		t.Fatalf("row %+v", r)
	}
}

func TestDrillOnePerServer(t *testing.T) {
	d, st, gw, c := drillWorld(t)
	ctx := context.Background()
	st.Q.UpsertServer(ctx, db.UpsertServerParams{ID: "srv_2", Name: "hk1", PublicIp: "5.6.7.8", CreatedAt: 1, UpdatedAt: 1})
	st.Q.UpsertEnvironment(ctx, db.UpsertEnvironmentParams{ID: "env_2", ProjectID: "prj_1", Name: "staging", ServerID: "srv_2", CreatedAt: 1, UpdatedAt: 1})
	st.Q.UpsertService(ctx, db.UpsertServiceParams{ID: "svc_db2", EnvironmentID: "env_2", Name: "acme-db", Kind: "postgres", Version: 17, BackupAt: "03:00", CreatedAt: 1, UpdatedAt: 1})
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	drillableBackup(t, st, "svc_db2", "bak_2", 1)
	queueDrill(t, st, "drl_running", "svc_db", "bak_1", "srv_1")
	st.Q.StartDrill(ctx, db.StartDrillParams{StartedAt: sqlNull(c.t.Add(-time.Minute).UnixMilli()), UpdatedAt: 1, ID: "drl_running"})
	queueDrill(t, st, "drl_waits", "svc_db", "bak_1", "srv_1")
	queueDrill(t, st, "drl_other", "svc_db2", "bak_2", "srv_2")
	d.Tick(ctx)
	if len(gw.sent) != 1 || gw.to[0] != "srv_2" || gw.sent[0].Key != "drill:drl_other" {
		t.Fatalf("sent %v to %v", gw.sent, gw.to)
	}
	if r := drillRow(t, st, "drl_waits"); r.State != "queued" {
		t.Fatalf("row %+v", r)
	}
	if r := drillRow(t, st, "drl_running"); r.State != "running" {
		t.Fatalf("row %+v", r)
	}
}

func TestDrillSkippedRecorded(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	gw.data = proto.DrillData{Skipped: "disk: 900 MB free, the copy needs about 2100 MB"}
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	d.Tick(context.Background())
	if r := drillRow(t, st, "drl_1"); r.State != "skipped" || r.Cause != "disk: 900 MB free, the copy needs about 2100 MB" {
		t.Fatalf("row %+v", r)
	}
	if rows, _ := st.Q.ListOutbox(context.Background()); len(rows) != 0 {
		t.Fatalf("outbox %+v", rows)
	}
	if events(st, "drill.skipped") != 1 {
		t.Fatal("no drill.skipped event")
	}
}

func TestDrillBackupGone(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	drillableBackup(t, st, "svc_db", "bak_2", 1)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	queueDrill(t, st, "drl_2", "svc_db", "bak_2", "srv_1")
	st.DB.Exec(`DELETE FROM backups WHERE id = 'bak_1'`)
	st.Q.MarkBackupDeleted(context.Background(), db.MarkBackupDeletedParams{UpdatedAt: 1, ID: "bak_2"})
	d.Tick(context.Background())
	for _, id := range []string{"drl_1", "drl_2"} {
		if r := drillRow(t, st, id); r.State != "skipped" || r.Cause != "the backup was removed before the drill ran" {
			t.Fatalf("row %+v", r)
		}
	}
	if len(gw.sent) != 0 {
		t.Fatalf("sent %v", gw.names())
	}
}

func TestDrillWithoutDrillKeySkipped(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	st.DB.Exec(`UPDATE backups SET drill_key = '' WHERE id = 'bak_1'`)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	d.Tick(context.Background())
	if r := drillRow(t, st, "drl_1"); r.State != "skipped" || r.Cause != "this backup has no drill key (made before restore drills, or by an older agent on hel1)" || len(gw.sent) != 0 {
		t.Fatalf("row %+v sent %v", r, gw.names())
	}
}

func TestDrillFailedOpensIncidentOkCloses(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	ctx := context.Background()
	st.Q.SetSetting(ctx, db.SetSettingParams{Key: "watch.url", Value: "https://watch.example"})
	gw.data = proto.DrillData{RestoreMs: 10, Rows: map[string]int64{"public.t": 0}}
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	d.Tick(ctx)
	if r := drillRow(t, st, "drl_1"); r.State != "failed" || r.Cause != "public.t came back empty (about 3 rows at backup)" || r.RestoreMs != 10 || r.TablesJson != `{"public.t":0}` {
		t.Fatalf("row %+v", r)
	}
	rows, _ := st.Q.ListOutbox(ctx)
	if len(rows) != 1 || rows[0].Incident != "drill:svc_db:failed" || rows[0].Action != "open" || rows[0].Quiet != 0 ||
		rows[0].Body != "acme-db restore drill failed: public.t came back empty (about 3 rows at backup)" {
		t.Fatalf("outbox %+v", rows)
	}
	gw.data = proto.DrillData{RestoreMs: 12, Rows: map[string]int64{"public.t": 3}}
	queueDrill(t, st, "drl_2", "svc_db", "bak_1", "srv_1")
	d.Tick(ctx)
	rows, _ = st.Q.ListOutbox(ctx)
	if len(rows) != 3 {
		t.Fatalf("outbox %+v", rows)
	}
	closed := map[string]bool{}
	for _, r := range rows[1:] {
		if r.Action != "close" || r.Quiet != 1 {
			t.Fatalf("outbox %+v", r)
		}
		closed[r.Incident] = true
	}
	if !closed["drill:svc_db:failed"] || !closed["drill:svc_db"] {
		t.Fatalf("closed %v", closed)
	}
	if events(st, "drill.failed") != 1 || events(st, "drill.recovered") != 2 {
		t.Fatal("events")
	}
}

func TestDrillAgentErrorFails(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	gw.fail = map[string]string{proto.CmdDrill: "verify: changed in storage"}
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	d.Tick(context.Background())
	if r := drillRow(t, st, "drl_1"); r.State != "failed" || r.Cause != "verify: changed in storage" {
		t.Fatalf("row %+v", r)
	}
}

func TestDrillStaleFailed(t *testing.T) {
	d, st, _, c := drillWorld(t)
	ctx := context.Background()
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	queueDrill(t, st, "drl_lost", "svc_db", "bak_1", "srv_1")
	st.Q.StartDrill(ctx, db.StartDrillParams{StartedAt: sqlNull(c.t.Add(-3*time.Hour - time.Minute).UnixMilli()), UpdatedAt: 1, ID: "drl_lost"})
	queueDrill(t, st, "drl_young", "svc_db", "bak_1", "srv_1")
	d.Tick(ctx)
	if r := drillRow(t, st, "drl_lost"); r.State != "failed" || r.Cause != "the agent did not finish this drill (server restarted or agent lost)" || !r.FinishedAt.Valid {
		t.Fatalf("row %+v", r)
	}
	if r := drillRow(t, st, "drl_young"); r.State != "ok" {
		t.Fatalf("the server is free again once the lost drill failed: %+v", r)
	}
}

func TestLatestDrillableBackup(t *testing.T) {
	_, st, _, _ := drillWorld(t)
	ctx := context.Background()
	drillableBackup(t, st, "svc_db", "bak_good", 10)
	drillableBackup(t, st, "svc_db", "bak_nokey", 20)
	st.DB.Exec(`UPDATE backups SET drill_key = '' WHERE id = 'bak_nokey'`)
	drillableBackup(t, st, "svc_db", "bak_volume", 30)
	st.DB.Exec(`UPDATE backups SET volume = 'data' WHERE id = 'bak_volume'`)
	drillableBackup(t, st, "svc_db", "bak_base", 40)
	st.DB.Exec(`UPDATE backups SET kind = 'base' WHERE id = 'bak_base'`)
	drillableBackup(t, st, "svc_db", "bak_failed", 50)
	st.DB.Exec(`UPDATE backups SET state = 'failed' WHERE id = 'bak_failed'`)
	drillableBackup(t, st, "svc_db", "bak_old", 5)
	b, err := st.Q.LatestDrillableBackup(ctx, "svc_db")
	if err != nil || b.ID != "bak_good" {
		t.Fatalf("%+v %v", b, err)
	}
}
