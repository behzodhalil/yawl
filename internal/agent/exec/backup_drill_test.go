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
		Key:     "k", RecoveryPubkey: rec.String()}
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
