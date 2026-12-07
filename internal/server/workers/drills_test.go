package workers

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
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
	c.t = utc("2026-10-24 03:30")
	gw := &drillAgent{data: proto.DrillData{RestoreMs: 4200, Rows: map[string]int64{"public.t": 3}}}
	return &Drills{St: st, GW: gw, V: b.V, Now: c.now}, st, gw, c
}

func drillableBackup(t *testing.T, st *store.Store, service, id string, at int64) {
	t.Helper()
	ctx := context.Background()
	if err := st.Q.InsertBackup(ctx, db.InsertBackupParams{ID: id, ServiceID: service, ObjectKey: "yawl/acme/" + id + ".dump.age", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	must(t, st.Q.FinishBackup(ctx, db.FinishBackupParams{State: "ok", Size: 1234, Sha256: "abc123", UpdatedAt: at, ID: id}))
	must(t, st.Q.SetBackupDrill(ctx, db.SetBackupDrillParams{DrillKey: "ab12cd34", StatsJson: `{"size":9000,"tables":{"public.t":3}}`, ID: id}))
	must(t, st.Q.SetBackupRoles(ctx, db.SetBackupRolesParams{RolesSha256: "def456", ID: id}))
}

func queueDrill(t *testing.T, st *store.Store, id, service, backup, server string) {
	t.Helper()
	if err := st.Q.InsertDrill(context.Background(), db.InsertDrillParams{ID: id, ServiceID: service, BackupID: backup, ServerID: server, CreatedAt: utc("2026-10-24 03:00").UnixMilli(), UpdatedAt: 1}); err != nil {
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

func events(t *testing.T, st *store.Store, kind string) int {
	t.Helper()
	var n int
	must(t, st.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, kind).Scan(&n))
	return n
}

func outboxRows(t *testing.T, st *store.Store) []db.Outbox {
	t.Helper()
	rows, err := st.Q.ListOutbox(context.Background())
	must(t, err)
	return rows
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func tick(t *testing.T, d *Drills) {
	t.Helper()
	must(t, d.Tick(context.Background()))
}

func exec(t *testing.T, st *store.Store, query string, args ...any) {
	t.Helper()
	_, err := st.DB.Exec(query, args...)
	must(t, err)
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
		if state, cause := judge("", c.base, c.rows); state != c.state || cause != c.cause {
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
	must(t, json.Unmarshal(gw.sent[0].Args, &a))
	if a.Project != "acme" || a.Env != "production" || a.Name != "acme-db" || a.Version != 17 || a.Key != "yawl/acme/bak_1.dump.age" ||
		a.SHA256 != "abc123" || a.DrillKey != "ab12cd34" || a.DBSizeBytes != 9000 || a.Storage.Bucket != "acme-backups" || a.RolesSHA256 != "def456" {
		t.Fatalf("args %+v", a)
	}
	r := drillRow(t, st, "drl_1")
	if r.State != "ok" || r.Cause != "" || r.RestoreMs != 4200 || r.TablesJson != `{"public.t":3}` || !r.StartedAt.Valid || !r.FinishedAt.Valid {
		t.Fatalf("row %+v", r)
	}
	if events(t, st, "drill.ok") != 1 {
		t.Fatal("no drill.ok event")
	}
}

func TestDrillWaitsForOfflineAgent(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	gw.down = map[string]bool{"srv_1": true}
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	tick(t, d)
	if r := drillRow(t, st, "drl_1"); r.State != "queued" || len(gw.sent) != 0 {
		t.Fatalf("row %+v sent %v", r, gw.names())
	}
	gw.down = nil
	tick(t, d)
	if r := drillRow(t, st, "drl_1"); r.State != "ok" {
		t.Fatalf("row %+v", r)
	}
}

func secondDB(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.Q.UpsertServer(ctx, db.UpsertServerParams{ID: "srv_2", Name: "hk1", PublicIp: "5.6.7.8", CreatedAt: 1, UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Q.UpsertEnvironment(ctx, db.UpsertEnvironmentParams{ID: "env_2", ProjectID: "prj_1", Name: "staging", ServerID: "srv_2", CreatedAt: 1, UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Q.UpsertService(ctx, db.UpsertServiceParams{ID: "svc_db2", EnvironmentID: "env_2", Name: "acme-db", Kind: "postgres", Version: 17, BackupAt: "03:00", CreatedAt: 1, UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &logs
}

func TestDrillQueueErrorSkipsOnlyThatService(t *testing.T) {
	d, st, gw, c := drillWorld(t)
	logs := captureLogs(t)
	gw.down = map[string]bool{"srv_1": true, "srv_2": true}
	secondDB(t, st)
	exec(t, st, `UPDATE services SET backup_at = '02:00'`)
	drillableBackup(t, st, "svc_db", "bak_1", utc("2026-10-24 02:10").UnixMilli())
	drillableBackup(t, st, "svc_db2", "bak_2", utc("2026-10-24 02:10").UnixMilli())
	exec(t, st, `CREATE TRIGGER svc_db_broken BEFORE INSERT ON drills WHEN NEW.service_id = 'svc_db' BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
	c.t = utc("2026-10-24 02:59")
	tick(t, d)
	c.t = utc("2026-10-24 03:00")
	tick(t, d)
	rows, err := st.Q.ListDrills(context.Background(), db.ListDrillsParams{ServiceID: "svc_db2", Limit: 10})
	must(t, err)
	if len(rows) != 1 || rows[0].State != "queued" || len(drills(t, st)) != 0 {
		t.Fatalf("svc_db2 %+v, svc_db %+v", rows, drills(t, st))
	}
	if !strings.Contains(logs.String(), "drill not queued") || !strings.Contains(logs.String(), "service=svc_db ") {
		t.Fatalf("%s", logs.String())
	}
}

func TestDrillUnreadableServiceSkipsItsRow(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	secondDB(t, st)
	exec(t, st, `UPDATE services SET kind = 'web', drill = 'broken' WHERE id = 'svc_db2'`)
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	queueDrill(t, st, "drl_broken", "svc_db2", "bak_1", "srv_2")
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	tick(t, d)
	if len(gw.sent) != 1 || gw.sent[0].Key != "drill:drl_1" {
		t.Fatalf("sent %v", gw.names())
	}
	if r := drillRow(t, st, "drl_broken"); r.State != "queued" {
		t.Fatalf("broken row %+v", r)
	}
}

func TestDrillCorruptStatsLogged(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	logs := captureLogs(t)
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	exec(t, st, `UPDATE backups SET stats_json = '{"size":' WHERE id = 'bak_1'`)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	tick(t, d)
	var a proto.DrillArgs
	must(t, json.Unmarshal(gw.sent[0].Args, &a))
	if a.DBSizeBytes != 0 || drillRow(t, st, "drl_1").State != "ok" {
		t.Fatalf("args %+v row %+v", a, drillRow(t, st, "drl_1"))
	}
	if !strings.Contains(logs.String(), "backup stats unreadable") || !strings.Contains(logs.String(), "backup=bak_1") {
		t.Fatalf("%s", logs.String())
	}
}

func TestDrillOnePerServer(t *testing.T) {
	d, st, gw, c := drillWorld(t)
	ctx := context.Background()
	secondDB(t, st)
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	drillableBackup(t, st, "svc_db2", "bak_2", 1)
	queueDrill(t, st, "drl_running", "svc_db", "bak_1", "srv_1")
	must(t, st.Q.StartDrill(ctx, db.StartDrillParams{StartedAt: sqlNull(c.t.Add(-time.Minute).UnixMilli()), UpdatedAt: 1, ID: "drl_running"}))
	queueDrill(t, st, "drl_waits", "svc_db", "bak_1", "srv_1")
	queueDrill(t, st, "drl_other", "svc_db2", "bak_2", "srv_2")
	tick(t, d)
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
	tick(t, d)
	if r := drillRow(t, st, "drl_1"); r.State != "skipped" || r.Cause != "disk: 900 MB free, the copy needs about 2100 MB" {
		t.Fatalf("row %+v", r)
	}
	if rows := outboxRows(t, st); len(rows) != 0 {
		t.Fatalf("outbox %+v", rows)
	}
	if events(t, st, "drill.skipped") != 1 {
		t.Fatal("no drill.skipped event")
	}
}

func TestDrillBackupGone(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	drillableBackup(t, st, "svc_db", "bak_2", 1)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	queueDrill(t, st, "drl_2", "svc_db", "bak_2", "srv_1")
	exec(t, st, `DELETE FROM backups WHERE id = 'bak_1'`)
	must(t, st.Q.MarkBackupDeleted(context.Background(), db.MarkBackupDeletedParams{UpdatedAt: 1, ID: "bak_2"}))
	tick(t, d)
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
	exec(t, st, `UPDATE backups SET drill_key = '' WHERE id = 'bak_1'`)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	tick(t, d)
	if r := drillRow(t, st, "drl_1"); r.State != "skipped" || r.Cause != "this backup has no drill key (made before restore drills, or by an older agent on hel1)" || len(gw.sent) != 0 {
		t.Fatalf("row %+v sent %v", r, gw.names())
	}
}

func TestDrillFailedOpensIncidentOkCloses(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	ctx := context.Background()
	must(t, st.Q.SetSetting(ctx, db.SetSettingParams{Key: "watch.url", Value: "https://watch.example"}))
	gw.data = proto.DrillData{RestoreMs: 10, Rows: map[string]int64{"public.t": 0}}
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	tick(t, d)
	if r := drillRow(t, st, "drl_1"); r.State != "failed" || r.Cause != "public.t came back empty (about 3 rows at backup)" || r.RestoreMs != 10 || r.TablesJson != `{"public.t":0}` {
		t.Fatalf("row %+v", r)
	}
	rows := outboxRows(t, st)
	if len(rows) != 1 || rows[0].Incident != "drill:svc_db:failed" || rows[0].Action != "open" || rows[0].Quiet != 0 ||
		rows[0].Body != "acme-db restore drill failed: public.t came back empty (about 3 rows at backup)" {
		t.Fatalf("outbox %+v", rows)
	}
	gw.data = proto.DrillData{RestoreMs: 12, Rows: map[string]int64{"public.t": 3}}
	queueDrill(t, st, "drl_2", "svc_db", "bak_1", "srv_1")
	tick(t, d)
	rows = outboxRows(t, st)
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
	if events(t, st, "drill.failed") != 1 || events(t, st, "drill.recovered") != 2 {
		t.Fatal("events")
	}
}

func TestDrillAgentErrorFails(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	gw.fail = map[string]string{proto.CmdDrill: "verify: changed in storage"}
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	tick(t, d)
	if r := drillRow(t, st, "drl_1"); r.State != "failed" || r.Cause != "verify: changed in storage" {
		t.Fatalf("row %+v", r)
	}
}

func TestDrillStaleFailed(t *testing.T) {
	d, st, _, c := drillWorld(t)
	ctx := context.Background()
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	queueDrill(t, st, "drl_lost", "svc_db", "bak_1", "srv_1")
	must(t, st.Q.StartDrill(ctx, db.StartDrillParams{StartedAt: sqlNull(c.t.Add(-3*time.Hour - time.Minute).UnixMilli()), UpdatedAt: 1, ID: "drl_lost"}))
	queueDrill(t, st, "drl_young", "svc_db", "bak_1", "srv_1")
	tick(t, d)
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
	exec(t, st, `UPDATE backups SET drill_key = '' WHERE id = 'bak_nokey'`)
	drillableBackup(t, st, "svc_db", "bak_volume", 30)
	exec(t, st, `UPDATE backups SET volume = 'data' WHERE id = 'bak_volume'`)
	drillableBackup(t, st, "svc_db", "bak_base", 40)
	exec(t, st, `UPDATE backups SET kind = 'base' WHERE id = 'bak_base'`)
	drillableBackup(t, st, "svc_db", "bak_failed", 50)
	exec(t, st, `UPDATE backups SET state = 'failed' WHERE id = 'bak_failed'`)
	drillableBackup(t, st, "svc_db", "bak_old", 5)
	b, err := st.Q.LatestDrillableBackup(ctx, db.LatestDrillableBackupParams{ServiceID: "svc_db"})
	if err != nil || b.ID != "bak_good" {
		t.Fatalf("%+v %v", b, err)
	}
	b, err = st.Q.LatestDrillableBackup(ctx, db.LatestDrillableBackupParams{ServiceID: "svc_db", Volume: "data"})
	if err != nil || b.ID != "bak_volume" {
		t.Fatalf("volume: %+v %v", b, err)
	}
}

func drills(t *testing.T, st *store.Store) []db.Drill {
	t.Helper()
	rows, err := st.Q.ListDrills(context.Background(), db.ListDrillsParams{ServiceID: "svc_db", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestDrillDueAfterBackup(t *testing.T) {
	d, st, gw, c := drillWorld(t)
	gw.down = map[string]bool{"srv_1": true}
	exec(t, st, `UPDATE services SET backup_at = '02:00' WHERE id = 'svc_db'`)
	drillableBackup(t, st, "svc_db", "bak_1", utc("2026-10-24 02:10").UnixMilli())
	c.t = utc("2026-10-24 02:59")
	tick(t, d)
	if rows := drills(t, st); len(rows) != 0 {
		t.Fatalf("drill before its time: %+v", rows)
	}
	c.t = utc("2026-10-24 03:00")
	tick(t, d)
	rows := drills(t, st)
	if len(rows) != 1 || rows[0].State != "queued" || rows[0].BackupID != "bak_1" || rows[0].ServerID != "srv_1" {
		t.Fatalf("rows %+v", rows)
	}
	c.t = utc("2026-10-24 09:00")
	tick(t, d)
	if rows := drills(t, st); len(rows) != 1 {
		t.Fatalf("a second drill the same day: %+v", rows)
	}
}

func TestNoDrillWhenOff(t *testing.T) {
	for name, setup := range map[string]func(*store.Store){
		"global off":  func(st *store.Store) { exec(t, st, `INSERT INTO settings (key, value) VALUES ('drill.enabled', '0')`) },
		"service off": func(st *store.Store) { exec(t, st, `UPDATE services SET drill = 0 WHERE id = 'svc_db'`) },
	} {
		d, st, _, c := drillWorld(t)
		exec(t, st, `UPDATE services SET created_at = ? WHERE id = 'svc_db'`, utc("2026-09-01 00:00").UnixMilli())
		setup(st)
		drillableBackup(t, st, "svc_db", "bak_1", 1)
		c.t = utc("2026-10-24 04:00")
		tick(t, d)
		if rows := drills(t, st); len(rows) != 0 {
			t.Fatalf("%s: rows %+v", name, rows)
		}
		if rows := outboxRows(t, st); len(rows) != 0 {
			t.Fatalf("%s: outbox %+v", name, rows)
		}
	}
}

func TestNoDrillableBackupSkips(t *testing.T) {
	d, st, gw, c := drillWorld(t)
	c.t = utc("2026-10-24 04:00")
	tick(t, d)
	rows := drills(t, st)
	if len(rows) != 1 || rows[0].State != "skipped" ||
		rows[0].Cause != "no backup has a drill key yet; it comes with the next backup (update the agent on hel1 if this lasts)" {
		t.Fatalf("rows %+v", rows)
	}
	if len(gw.sent) != 0 {
		t.Fatalf("sent %v", gw.names())
	}
}

func missedRows(t *testing.T, st *store.Store) []db.Outbox {
	t.Helper()
	rows := outboxRows(t, st)
	var out []db.Outbox
	for _, r := range rows {
		if r.Incident == "drill:svc_db" {
			out = append(out, r)
		}
	}
	return out
}

func undrillableBackup(t *testing.T, st *store.Store, service, volume, id string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	must(t, st.Q.InsertBackup(ctx, db.InsertBackupParams{ID: id, ServiceID: service, Volume: volume, ObjectKey: "yawl/acme/" + id + ".age", CreatedAt: at.UnixMilli(), UpdatedAt: at.UnixMilli()}))
	must(t, st.Q.FinishBackup(ctx, db.FinishBackupParams{State: "ok", Size: 10, Sha256: "abc", UpdatedAt: at.UnixMilli(), ID: id}))
}

func TestDrillMissedAfter8Days(t *testing.T) {
	d, st, _, c := drillWorld(t)
	exec(t, st, `DELETE FROM settings WHERE key = 'drill.on_at'`)
	exec(t, st, `UPDATE services SET created_at = ? WHERE id = 'svc_db'`, c.t.Add(-8*24*time.Hour-time.Hour).UnixMilli())
	undrillableBackup(t, st, "svc_db", "", "bak_first", c.t.Add(-8*24*time.Hour-time.Hour))
	tick(t, d)
	rows := missedRows(t, st)
	if len(rows) != 1 || rows[0].Action != "open" || rows[0].Body != "acme-db: no restore drill has passed in 8 days (last: never)." {
		t.Fatalf("outbox %+v", rows)
	}
	var kind string
	st.DB.QueryRow(`SELECT kind FROM events WHERE id = ?`, rows[0].EventID).Scan(&kind)
	if kind != "drill.missed" {
		t.Fatalf("event kind %q", kind)
	}
	c.t = c.t.Add(time.Minute)
	tick(t, d)
	if rows := missedRows(t, st); len(rows) != 1 {
		t.Fatalf("missed twice: %+v", rows)
	}

	d, st, _, c = drillWorld(t)
	exec(t, st, `DELETE FROM settings WHERE key = 'drill.on_at'`)
	exec(t, st, `UPDATE services SET created_at = ? WHERE id = 'svc_db'`, c.t.Add(-7*24*time.Hour).UnixMilli())
	undrillableBackup(t, st, "svc_db", "", "bak_first", c.t.Add(-7*24*time.Hour))
	tick(t, d)
	if rows := missedRows(t, st); len(rows) != 0 {
		t.Fatalf("a 7-day-old service missed: %+v", rows)
	}
}

func TestDrillMissedNeedsABackup(t *testing.T) {
	d, st, _, c := drillWorld(t)
	exec(t, st, `DELETE FROM settings WHERE key = 'drill.on_at'`)
	exec(t, st, `UPDATE services SET created_at = ? WHERE id = 'svc_db'`, c.t.Add(-30*24*time.Hour).UnixMilli())
	tick(t, d)
	if rows := missedRows(t, st); len(rows) != 0 {
		t.Fatalf("missed with no backup at all: %+v", rows)
	}
}

func TestDrillMissedCountsFromNewVolumesFirstBackup(t *testing.T) {
	d, st, _, c := drillWorld(t)
	withVolume(t, st)
	exec(t, st, `DELETE FROM settings WHERE key = 'drill.on_at'`)
	exec(t, st, `UPDATE services SET created_at = ?`, c.t.Add(-30*24*time.Hour).UnixMilli())
	undrillableBackup(t, st, "svc_1", "data", "bak_data", c.t.Add(-time.Hour))
	tick(t, d)
	opened := func() []string {
		var out []string
		for _, r := range outboxRows(t, st) {
			if r.Action == "open" && strings.HasPrefix(r.Incident, "drill:") {
				out = append(out, r.Incident)
			}
		}
		return out
	}
	if got := opened(); len(got) != 0 {
		t.Fatalf("a volume backed up today missed: %v", got)
	}
	c.t = c.t.Add(8 * 24 * time.Hour)
	tick(t, d)
	if got := opened(); len(got) != 1 || got[0] != "drill:svc_1:data" {
		t.Fatalf("after 8 days without a drill: %v", got)
	}
}

func TestDrillMissedCountsFromSwitchOn(t *testing.T) {
	for _, key := range []string{"drill.on_at", "drill.on_at.svc_db"} {
		d, st, _, c := drillWorld(t)
		ctx := context.Background()
		exec(t, st, `UPDATE services SET created_at = ? WHERE id = 'svc_db'`, c.t.Add(-30*24*time.Hour).UnixMilli())
		undrillableBackup(t, st, "svc_db", "", "bak_old", c.t.Add(-30*24*time.Hour))
		must(t, st.Q.SetSetting(ctx, db.SetSettingParams{Key: key, Value: strconv.FormatInt(c.t.Add(-time.Hour).UnixMilli(), 10)}))
		tick(t, d)
		if rows := missedRows(t, st); len(rows) != 0 {
			t.Fatalf("%s: missed right after drills came back on: %+v", key, rows)
		}
	}
}

func TestNoDrillMissedOnReleaseDay(t *testing.T) {
	d, st, _, c := drillWorld(t)
	c.t = time.Now()
	exec(t, st, `UPDATE services SET created_at = ? WHERE id = 'svc_db'`, c.t.Add(-30*24*time.Hour).UnixMilli())
	undrillableBackup(t, st, "svc_db", "", "bak_old", c.t.Add(-30*24*time.Hour))
	tick(t, d)
	if rows := missedRows(t, st); len(rows) != 0 {
		t.Fatalf("a database older than drills missed one on release day: %+v", rows)
	}
}

func TestDrillRetention(t *testing.T) {
	d, st, _, c := drillWorld(t)
	ctx := context.Background()
	for id, age := range map[string]time.Duration{"drl_old": 91 * 24 * time.Hour, "drl_kept": 89 * 24 * time.Hour} {
		at := c.t.Add(-age).UnixMilli()
		must(t, st.Q.InsertDrill(ctx, db.InsertDrillParams{ID: id, ServiceID: "svc_db", BackupID: "bak_x", ServerID: "srv_1", CreatedAt: at, UpdatedAt: at}))
		must(t, st.Q.FinishDrill(ctx, db.FinishDrillParams{State: "ok", FinishedAt: sqlNull(at), UpdatedAt: at, ID: id}))
	}
	tick(t, d)
	if _, err := st.Q.GetDrill(ctx, "drl_old"); err == nil {
		t.Fatal("a 91-day-old drill was kept")
	}
	if _, err := st.Q.GetDrill(ctx, "drl_kept"); err != nil {
		t.Fatalf("an 89-day-old drill was deleted: %v", err)
	}
}

func TestRunWaitsForItsBackup(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	drillableBackup(t, st, "svc_db", "bak_1", 1)
	exec(t, st, `UPDATE backups SET state = 'queued', drill_key = '' WHERE id = 'bak_1'`)
	queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
	tick(t, d)
	if r := drillRow(t, st, "drl_1"); r.State != "queued" || len(gw.sent) != 0 {
		t.Fatalf("row %+v sent %v", r, gw.names())
	}
	exec(t, st, `UPDATE backups SET state = 'running' WHERE id = 'bak_1'`)
	tick(t, d)
	if r := drillRow(t, st, "drl_1"); r.State != "queued" || len(gw.sent) != 0 {
		t.Fatalf("row %+v sent %v", r, gw.names())
	}
	exec(t, st, `UPDATE backups SET state = 'ok', drill_key = 'ab12cd34' WHERE id = 'bak_1'`)
	tick(t, d)
	if r := drillRow(t, st, "drl_1"); r.State != "ok" || len(gw.sent) != 1 {
		t.Fatalf("row %+v sent %v", r, gw.names())
	}

	drillableBackup(t, st, "svc_db", "bak_2", 2)
	exec(t, st, `UPDATE backups SET state = 'failed', cause = 'pg_dump: connection refused', drill_key = '' WHERE id = 'bak_2'`)
	queueDrill(t, st, "drl_2", "svc_db", "bak_2", "srv_1")
	tick(t, d)
	if r := drillRow(t, st, "drl_2"); r.State != "skipped" || r.Cause != "the backup it waited for failed: pg_dump: connection refused" {
		t.Fatalf("row %+v", r)
	}
	if n := events(t, st, "drill.failed"); n != 0 {
		t.Fatalf("a failed backup also opened %d drill incidents", n)
	}
}

func TestQueuedDrillSkippedWhenSwitchedOff(t *testing.T) {
	for name, off := range map[string]string{
		"global off":  `INSERT INTO settings (key, value) VALUES ('drill.enabled', '0')`,
		"service off": `UPDATE services SET drill = 0 WHERE id = 'svc_db'`,
	} {
		d, st, gw, _ := drillWorld(t)
		drillableBackup(t, st, "svc_db", "bak_1", 1)
		queueDrill(t, st, "drl_1", "svc_db", "bak_1", "srv_1")
		exec(t, st, off)
		tick(t, d)
		if r := drillRow(t, st, "drl_1"); r.State != "skipped" || r.Cause != "restore drills are off" || len(gw.sent) != 0 {
			t.Fatalf("%s: row %+v sent %v", name, r, gw.names())
		}
	}
}

func TestJudgeVolumeExact(t *testing.T) {
	base := &proto.DBStats{SizeBytes: 100, Tables: map[string]int64{"files": 4, "bytes": 100}}
	for _, c := range []struct {
		name         string
		base         *proto.DBStats
		rows         map[string]int64
		state, cause string
	}{
		{"equal", base, map[string]int64{"files": 4, "bytes": 100}, "ok", ""},
		{"one file short", base, map[string]int64{"files": 3, "bytes": 100}, "failed", "files: 3 restored, 4 at backup"},
		{"one byte more", base, map[string]int64{"files": 4, "bytes": 101}, "failed", "bytes: 101 restored, 100 at backup"},
		{"missing", base, map[string]int64{"files": 4}, "failed", "bytes is missing"},
		{"empty volume", &proto.DBStats{Tables: map[string]int64{"files": 0, "bytes": 0}}, map[string]int64{"files": 0, "bytes": 0}, "ok", ""},
		{"no baseline", nil, map[string]int64{"files": 0, "bytes": 0}, "ok", ""},
	} {
		if state, cause := judge("data", c.base, c.rows); state != c.state || cause != c.cause {
			t.Errorf("%s: %q %q, want %q %q", c.name, state, cause, c.state, c.cause)
		}
	}
}

func withVolume(t *testing.T, st *store.Store) {
	t.Helper()
	exec(t, st, `UPDATE services SET volumes_json = '[{"name":"data","path":"/data"},{"name":"uploads","path":"/u"}]', backup_at = '03:00', current_deploy_id = 'dep_x' WHERE id = 'svc_1'`)
}

func volumeBackup(t *testing.T, st *store.Store, id, volume string, at int64) {
	t.Helper()
	drillableBackup(t, st, "svc_1", id, at)
	exec(t, st, `UPDATE backups SET volume = ?, stats_json = '{"size":100,"tables":{"files":4,"bytes":100}}' WHERE id = ?`, volume, id)
}

func TestVolumeDrillJudgedExactly(t *testing.T) {
	d, st, gw, c := drillWorld(t)
	must(t, st.Q.SetSetting(context.Background(), db.SetSettingParams{Key: "watch.url", Value: "https://watch.example"}))
	withVolume(t, st)
	volumeBackup(t, st, "bak_v", "data", 1)
	must(t, st.Q.InsertDrill(context.Background(), db.InsertDrillParams{ID: "drl_v", ServiceID: "svc_1", Volume: "data", BackupID: "bak_v", ServerID: "srv_1", CreatedAt: c.t.UnixMilli(), UpdatedAt: 1}))
	gw.data = proto.DrillData{RestoreMs: 50, Rows: map[string]int64{"files": 3, "bytes": 100}}
	tick(t, d)
	var a proto.DrillArgs
	must(t, json.Unmarshal(gw.sent[0].Args, &a))
	if a.Kind != "web" || a.Volume != "data" || a.Name != "api" || a.DBSizeBytes != 100 || a.Key != "yawl/acme/bak_v.dump.age" {
		t.Fatalf("args %+v", a)
	}
	if r := drillRow(t, st, "drl_v"); r.State != "failed" || r.Cause != "files: 3 restored, 4 at backup" || r.Volume != "data" {
		t.Fatalf("row %+v", r)
	}
	rows := outboxRows(t, st)
	if len(rows) != 1 || rows[0].Incident != "drill:svc_1:data:failed" || rows[0].Body != "api volume data restore drill failed: files: 3 restored, 4 at backup" {
		t.Fatalf("outbox %+v", rows)
	}
	gw.data = proto.DrillData{RestoreMs: 50, Rows: map[string]int64{"files": 4, "bytes": 100}}
	must(t, st.Q.InsertDrill(context.Background(), db.InsertDrillParams{ID: "drl_v2", ServiceID: "svc_1", Volume: "data", BackupID: "bak_v", ServerID: "srv_1", CreatedAt: c.t.UnixMilli(), UpdatedAt: 2}))
	tick(t, d)
	closed := map[string]bool{}
	for _, r := range outboxRows(t, st)[1:] {
		closed[r.Incident] = r.Action == "close"
	}
	if drillRow(t, st, "drl_v2").State != "ok" || !closed["drill:svc_1:data:failed"] || !closed["drill:svc_1:data"] || len(closed) != 2 {
		t.Fatalf("closed %v", closed)
	}
}

func TestDrillScheduledPerTarget(t *testing.T) {
	d, st, gw, c := drillWorld(t)
	gw.down = map[string]bool{"srv_1": true}
	withVolume(t, st)
	exec(t, st, `UPDATE services SET backup_at = '02:00'`)
	at := utc("2026-10-24 02:10").UnixMilli()
	drillableBackup(t, st, "svc_db", "bak_db", at)
	volumeBackup(t, st, "bak_data", "data", at)
	volumeBackup(t, st, "bak_up", "uploads", at)
	c.t = utc("2026-10-24 02:59")
	tick(t, d)
	c.t = utc("2026-10-24 03:00")
	tick(t, d)
	got := map[string]string{}
	for _, r := range append(drills(t, st), volumeDrills(t, st)...) {
		got[r.ServiceID+"/"+r.Volume] = r.State + " " + r.BackupID
	}
	want := map[string]string{"svc_db/": "queued bak_db", "svc_1/data": "queued bak_data", "svc_1/uploads": "queued bak_up"}
	if len(got) != len(want) || got["svc_db/"] != want["svc_db/"] || got["svc_1/data"] != want["svc_1/data"] || got["svc_1/uploads"] != want["svc_1/uploads"] {
		t.Fatalf("got %v", got)
	}
}

func volumeDrills(t *testing.T, st *store.Store) []db.Drill {
	t.Helper()
	var out []db.Drill
	for _, v := range []string{"data", "uploads"} {
		rows, err := st.Q.ListDrills(context.Background(), db.ListDrillsParams{ServiceID: "svc_1", Volume: v, Limit: 100})
		must(t, err)
		out = append(out, rows...)
	}
	return out
}

func TestDrillMixedFleetOldAgent(t *testing.T) {
	d, st, gw, c := drillWorld(t)
	ctx := context.Background()
	_, err := st.Q.UpsertService(ctx, db.UpsertServiceParams{ID: "svc_my", EnvironmentID: "env_1", Name: "acme-my", Kind: "mysql", Version: 8, BackupAt: "03:00", CreatedAt: 1, UpdatedAt: 1})
	must(t, err)
	drillableBackup(t, st, "svc_db", "bak_pg", utc("2026-10-24 02:10").UnixMilli())
	drillableBackup(t, st, "svc_my", "bak_my", utc("2026-10-24 02:10").UnixMilli())
	exec(t, st, `UPDATE backups SET drill_key = '', stats_json = '' WHERE id = 'bak_my'`)
	c.t = utc("2026-10-24 04:00")
	tick(t, d)
	my, err := st.Q.ListDrills(ctx, db.ListDrillsParams{ServiceID: "svc_my", Limit: 10})
	must(t, err)
	if len(my) != 1 || my[0].State != "skipped" || my[0].Cause != "no backup has a drill key yet; it comes with the next backup (update the agent on hel1 if this lasts)" {
		t.Fatalf("mysql drills %+v", my)
	}
	if len(gw.sent) != 1 || gw.sent[0].Key != "drill:"+drills(t, st)[0].ID {
		t.Fatalf("sent %v", gw.names())
	}
	var a proto.DrillArgs
	must(t, json.Unmarshal(gw.sent[0].Args, &a))
	if a.Kind != "postgres" || a.Volume != "" {
		t.Fatalf("args %+v", a)
	}
	if rows := outboxRows(t, st); len(rows) != 0 {
		t.Fatalf("outbox %+v", rows)
	}
}

func TestDrillMissedPerTarget(t *testing.T) {
	d, st, _, c := drillWorld(t)
	withVolume(t, st)
	exec(t, st, `DELETE FROM settings WHERE key = 'drill.on_at'`)
	exec(t, st, `UPDATE services SET created_at = ?`, c.t.Add(-9*24*time.Hour).UnixMilli())
	undrillableBackup(t, st, "svc_db", "", "bak_db", c.t.Add(-9*24*time.Hour))
	undrillableBackup(t, st, "svc_1", "data", "bak_data", c.t.Add(-9*24*time.Hour))
	volumeBackup(t, st, "bak_up", "uploads", 1)
	must(t, st.Q.InsertDrill(context.Background(), db.InsertDrillParams{ID: "drl_up", ServiceID: "svc_1", Volume: "uploads", BackupID: "bak_up", ServerID: "srv_1", CreatedAt: c.t.Add(-time.Hour).UnixMilli(), UpdatedAt: 1}))
	must(t, st.Q.FinishDrill(context.Background(), db.FinishDrillParams{State: "ok", FinishedAt: sqlNull(c.t.Add(-time.Hour).UnixMilli()), UpdatedAt: 1, ID: "drl_up"}))
	tick(t, d)
	opened := map[string]string{}
	for _, r := range outboxRows(t, st) {
		if r.Action == "open" {
			opened[r.Incident] = r.Body
		}
	}
	want := map[string]string{
		"drill:svc_db":     "acme-db: no restore drill has passed in 8 days (last: never).",
		"drill:svc_1:data": "api volume data: no restore drill has passed in 8 days (last: never).",
	}
	if len(opened) != 2 || opened["drill:svc_db"] != want["drill:svc_db"] || opened["drill:svc_1:data"] != want["drill:svc_1:data"] {
		t.Fatalf("opened %v", opened)
	}
	c.t = c.t.Add(time.Minute)
	tick(t, d)
	n := 0
	for _, r := range outboxRows(t, st) {
		if r.Action == "open" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("%d opens after a second tick", n)
	}
}

func TestValkeyDrillCarriesUsedMemory(t *testing.T) {
	d, st, gw, _ := drillWorld(t)
	ctx := context.Background()
	_, err := st.Q.UpsertService(ctx, db.UpsertServiceParams{ID: "svc_vk", EnvironmentID: "env_1", Name: "acme-vk", Kind: "valkey", Version: 8, BackupAt: "03:00", CreatedAt: 1, UpdatedAt: 1})
	must(t, err)
	drillableBackup(t, st, "svc_vk", "bak_vk", 1)
	exec(t, st, `UPDATE backups SET stats_json = '{"size":15,"tables":{"keys":100},"used_memory":5000000}' WHERE id = 'bak_vk'`)
	gw.data = proto.DrillData{RestoreMs: 10, Rows: map[string]int64{"keys": 100}}
	queueDrill(t, st, "drl_vk", "svc_vk", "bak_vk", "srv_1")
	tick(t, d)
	if len(gw.sent) != 1 {
		t.Fatalf("sent %v", gw.names())
	}
	var a proto.DrillArgs
	must(t, json.Unmarshal(gw.sent[0].Args, &a))
	if a.Kind != "valkey" || a.UsedMemoryBytes != 5000000 || a.DBSizeBytes != 15 {
		t.Fatalf("args %+v", a)
	}
	if r := drillRow(t, st, "drl_vk"); r.State != "ok" {
		t.Fatalf("row %+v", r)
	}
}
