package exec

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/behzodhalil/yawl/internal/agent/backup"
	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
	"github.com/behzodhalil/yawl/internal/seal"
)

const baselineJSON = `{"size":1000,"tables":{"public.users":42}}`

func runBackup(t *testing.T, baselineExit int, mutate func(*proto.BackupArgs, *Dispatcher)) (proto.BackupData, *runtime.Fake, string) {
	t.Helper()
	rt := &runtime.Fake{OnRun: func(s runtime.ContainerSpec, _ []byte) (string, int, string, error) {
		if slices.Contains(s.Cmd, "psql") {
			if baselineExit != 0 {
				return "", baselineExit, "no", nil
			}
			return baselineJSON, 0, "", nil
		}
		return "dump-bytes", 0, "", nil
	}}
	kr, sealTo := keyring(t)
	d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
	d.Keys = kr
	d.DrillDir = t.TempDir()
	rec, _, _ := seal.GenerateKey()
	a := proto.BackupArgs{
		Project: "acme", Env: "production", Name: "acme-db", Version: 17, Password: sealTo("pw-123456"),
		Storage: proto.Storage{Endpoint: s3Complete(t, false), Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk-123456", Insecure: true},
		Key:     "k.dump.age", RecoveryPubkey: rec.String()}
	mutate(&a, d)
	res := d.Handle(context.Background(), cmd(t, proto.CmdBackup, a))
	if !res.OK {
		t.Fatalf("%+v", res)
	}
	var data proto.BackupData
	if err := json.Unmarshal(res.Data, &data); err != nil {
		t.Fatal(err)
	}
	return data, rt, d.DrillDir
}

func ranIndex(rt *runtime.Fake, program string) int {
	for i, r := range rt.Ran {
		if len(r.Spec.Cmd) > 0 && r.Spec.Cmd[0] == program {
			return i
		}
	}
	return -1
}

func TestBackupWithDrillReturnsFingerprintAndStats(t *testing.T) {
	data, rt, dir := runBackup(t, 0, func(a *proto.BackupArgs, _ *Dispatcher) { a.Drill = true })
	id, err := backup.DrillKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if data.DrillKey != backup.Fingerprint(id.Recipient()) {
		t.Fatalf("drill key %q", data.DrillKey)
	}
	if data.Stats == nil || data.Stats.SizeBytes != 1000 || data.Stats.Tables["public.users"] != 42 {
		t.Fatalf("stats %+v", data.Stats)
	}
	psql, dump := ranIndex(rt, "psql"), ranIndex(rt, "pg_dump")
	if psql < 0 || dump < 0 || psql > dump {
		t.Fatalf("psql at %d, pg_dump at %d", psql, dump)
	}
	if !strings.Contains(strings.Join(rt.Ran[psql].Spec.Cmd, " "), baselineSQL) {
		t.Fatalf("baseline cmd %v", rt.Ran[psql].Spec.Cmd)
	}
}

func TestBackupWithoutDrillUnchanged(t *testing.T) {
	data, rt, _ := runBackup(t, 0, func(a *proto.BackupArgs, _ *Dispatcher) {})
	if ranIndex(rt, "psql") >= 0 || data.DrillKey != "" || data.Stats != nil {
		t.Fatalf("%+v ran %+v", data, rt.Ran)
	}
}

func TestBaseBackupIgnoresDrill(t *testing.T) {
	data, rt, _ := runBackup(t, 0, func(a *proto.BackupArgs, _ *Dispatcher) { a.Base, a.Drill = true, true })
	if data.DrillKey != "" || data.Stats != nil || ranIndex(rt, "psql") >= 0 {
		t.Fatalf("%+v", data)
	}
}

func TestBaselineFailureFailsBackupNot(t *testing.T) {
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	data, _, _ := runBackup(t, 1, func(a *proto.BackupArgs, _ *Dispatcher) { a.Drill = true })
	if data.Stats != nil || data.DrillKey == "" {
		t.Fatalf("%+v", data)
	}
	if !strings.Contains(logs.String(), "drill baseline not read") || !strings.Contains(logs.String(), "db=acme-db") ||
		strings.Contains(logs.String(), "pw-123456") {
		t.Fatalf("%s", logs.String())
	}
}

func TestBrokenDrillKeyFailsBackupNot(t *testing.T) {
	data, rt, _ := runBackup(t, 0, func(a *proto.BackupArgs, d *Dispatcher) {
		a.Drill = true
		if err := os.WriteFile(filepath.Join(d.DrillDir, "drill.key"), []byte("not a key"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if data.DrillKey != "" || data.Stats != nil || ranIndex(rt, "pg_dump") < 0 {
		t.Fatalf("%+v ran %+v", data, rt.Ran)
	}
}

func TestBackupWithDrillEveryDumpKind(t *testing.T) {
	for kind, marks := range map[string][]string{
		"mysql":      {"mysql", "information_schema_stats_expiry = 0", "TABLE_ROWS"},
		"mariadb":    {"mariadb", "TABLE_ROWS"},
		"mongodb":    {"mongosh", "estimatedDocumentCount()"},
		"clickhouse": {"clickhouse-client", "total_rows", "bytes_on_disk"},
	} {
		calls := 0
		rt := &runtime.Fake{OnRun: func(runtime.ContainerSpec, []byte) (string, int, string, error) {
			calls++
			if calls == 1 {
				return `{"size":2000,"tables":{"app.t":3}}`, 0, "", nil
			}
			return "dump-bytes", 0, "", nil
		}}
		kr, sealTo := keyring(t)
		d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
		d.Keys = kr
		d.DrillDir = t.TempDir()
		rec, _, _ := seal.GenerateKey()
		res := d.Handle(context.Background(), cmd(t, proto.CmdBackup, proto.BackupArgs{Kind: kind, Project: "acme", Env: "production", Name: "acme-db", Version: 8,
			Password: sealTo("pw-123456"), Drill: true, Key: "k", RecoveryPubkey: rec.String(),
			Storage: proto.Storage{Endpoint: s3Complete(t, false), Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk-123456", Insecure: true}}))
		var data proto.BackupData
		json.Unmarshal(res.Data, &data)
		id, _ := backup.DrillKey(d.DrillDir)
		if !res.OK || data.DrillKey != backup.Fingerprint(id.Recipient()) || data.Stats == nil || data.Stats.SizeBytes != 2000 || data.Stats.Tables["app.t"] != 3 {
			t.Fatalf("%s: %+v %+v", kind, res, data)
		}
		if len(rt.Ran) != 2 || !slices.Equal(rt.Ran[1].Spec.Cmd, engines[kind].dump("acme-db")) {
			t.Fatalf("%s: ran %+v", kind, rt.Ran)
		}
		baseline := strings.Join(rt.Ran[0].Spec.Cmd, " ")
		for _, m := range marks {
			if !strings.Contains(baseline, m) {
				t.Fatalf("%s: baseline %q lacks %q", kind, baseline, m)
			}
		}
		if kind == "mariadb" && strings.Contains(baseline, "stats_expiry") {
			t.Fatalf("mariadb has no information_schema_stats_expiry: %q", baseline)
		}
		if rt.Ran[0].Spec.Network != "yawl-acme-production" || len(rt.Ran[0].Spec.Env) == 0 {
			t.Fatalf("%s: baseline spec %+v", kind, rt.Ran[0].Spec)
		}
	}
}

func TestBackupWithoutDrillRunsNoBaselineForAnyKind(t *testing.T) {
	for _, kind := range []string{"mysql", "mariadb", "mongodb", "clickhouse"} {
		rt := &runtime.Fake{OnRun: func(runtime.ContainerSpec, []byte) (string, int, string, error) { return "dump-bytes", 0, "", nil }}
		kr, sealTo := keyring(t)
		d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
		d.Keys = kr
		d.DrillDir = t.TempDir()
		rec, _, _ := seal.GenerateKey()
		res := d.Handle(context.Background(), cmd(t, proto.CmdBackup, proto.BackupArgs{Kind: kind, Project: "acme", Env: "production", Name: "acme-db", Version: 8,
			Password: sealTo("pw-123456"), Key: "k", RecoveryPubkey: rec.String(),
			Storage: proto.Storage{Endpoint: s3Complete(t, false), Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk-123456", Insecure: true}}))
		var data proto.BackupData
		json.Unmarshal(res.Data, &data)
		if !res.OK || data.DrillKey != "" || data.Stats != nil || len(rt.Ran) != 1 {
			t.Fatalf("%s: %+v %+v ran %d", kind, res, data, len(rt.Ran))
		}
	}
}

func TestBackupKeepsRolesNextToTheDump(t *testing.T) {
	data, rt, _ := runBackup(t, 0, func(a *proto.BackupArgs, _ *Dispatcher) { a.Drill = true })
	if len(data.RolesSHA256) != 64 {
		t.Fatalf("%+v", data)
	}
	dump, roles := ranIndex(rt, "pg_dump"), ranIndex(rt, "pg_dumpall")
	if roles < 0 || roles < dump {
		t.Fatalf("pg_dump at %d, pg_dumpall at %d", dump, roles)
	}
	s := rt.Ran[roles].Spec
	if strings.Join(s.Cmd, " ") != "pg_dumpall --roles-only -h acme-db -U app -l app" || !slices.Contains(s.Env, "PGPASSWORD=pw-123456") ||
		s.Network != "yawl-acme-production" || s.Image != "pgvector/pgvector:pg17-trixie" {
		t.Fatalf("roles container %+v", s)
	}
}

func TestRolesFailureFailsBackupNot(t *testing.T) {
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	data, rt, _ := runBackup(t, 0, func(_ *proto.BackupArgs, d *Dispatcher) {
		fake := d.rt.(*runtime.Fake)
		next := fake.OnRun
		fake.OnRun = func(s runtime.ContainerSpec, in []byte) (string, int, string, error) {
			if s.Cmd[0] == "pg_dumpall" {
				return "", 1, "permission denied", nil
			}
			return next(s, in)
		}
	})
	if data.RolesSHA256 != "" || data.SHA256 == "" || ranIndex(rt, "pg_dumpall") < 0 {
		t.Fatalf("%+v", data)
	}
	if !strings.Contains(logs.String(), "roles not backed up") || !strings.Contains(logs.String(), "db=acme-db") || !strings.Contains(logs.String(), "permission denied") {
		t.Fatalf("%s", logs.String())
	}
}

func TestOtherBackupsKeepNoRoles(t *testing.T) {
	for _, mutate := range []func(*proto.BackupArgs){func(a *proto.BackupArgs) { a.Base = true }, func(a *proto.BackupArgs) { a.Kind = "mysql" }} {
		data, rt, _ := runBackup(t, 0, func(a *proto.BackupArgs, _ *Dispatcher) { mutate(a) })
		if data.RolesSHA256 != "" || ranIndex(rt, "pg_dumpall") >= 0 {
			t.Fatalf("%+v", data)
		}
	}
}

func TestRolesOnlyForDumpKeys(t *testing.T) {
	data, rt, _ := runBackup(t, 0, func(a *proto.BackupArgs, _ *Dispatcher) { a.Key = "k.sql.age" })
	if data.RolesSHA256 != "" || ranIndex(rt, "pg_dumpall") >= 0 || data.SHA256 == "" {
		t.Fatalf("%+v ran %+v", data, rt.Ran)
	}
}
