package exec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/behzodhalil/yawl/internal/agent/backup"
	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
)

const gb = uint64(1) << 30

func stubHost(t *testing.T, disk func() (free, total uint64), mem uint64) {
	t.Helper()
	oldDisk, oldMem := freeDisk, memAvailable
	freeDisk = func(string) (uint64, uint64) { return disk() }
	memAvailable = func() uint64 { return mem }
	t.Cleanup(func() { freeDisk, memAvailable = oldDisk, oldMem })
}

func roomyDisk() (uint64, uint64) { return 50 * gb, 100 * gb }

func drillSetup(t *testing.T, onRun func(runtime.ContainerSpec, []byte) (string, int, string, error)) (*Dispatcher, *runtime.Fake, proto.DrillArgs) {
	t.Helper()
	rt := &runtime.Fake{OnRun: onRun}
	kr, _ := keyring(t)
	d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
	d.Keys = kr
	d.DrillDir = t.TempDir()
	id, err := backup.DrillKey(d.DrillDir)
	if err != nil {
		t.Fatal(err)
	}
	var enc bytes.Buffer
	w, _ := age.Encrypt(&enc, id.Recipient())
	io.WriteString(w, "PGDMP the dump")
	w.Close()
	stubHost(t, roomyDisk, 4*gb)
	return d, rt, proto.DrillArgs{Project: "acme", Env: "production", Name: "acme-db", Version: 17,
		Storage: proto.Storage{Endpoint: s3Serving(t, enc.Bytes()), Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk-123456", Insecure: true},
		Key:     "k", SHA256: sumOf(enc.Bytes()), DrillKey: backup.Fingerprint(id.Recipient()), DBSizeBytes: int64(gb)}
}

func counts(runtime.ContainerSpec, []byte) (string, int, string, error) {
	return `{"public.users":42}`, 0, "", nil
}

func runDrill(t *testing.T, d *Dispatcher, a proto.DrillArgs) (proto.Result, proto.DrillData) {
	t.Helper()
	res := d.Handle(context.Background(), cmd(t, proto.CmdDrill, a))
	var data proto.DrillData
	if res.OK {
		if err := json.Unmarshal(res.Data, &data); err != nil {
			t.Fatal(err)
		}
	}
	return res, data
}

func TestDrillCountsRows(t *testing.T) {
	var stdin []byte
	d, rt, a := drillSetup(t, func(s runtime.ContainerSpec, in []byte) (string, int, string, error) {
		stdin = in
		return counts(s, in)
	})
	res, data := runDrill(t, d, a)
	if !res.OK || data.Skipped != "" || data.Rows["public.users"] != 42 || data.RestoreMs < 0 {
		t.Fatalf("%+v %+v", res, data)
	}
	if string(stdin) != "0\nPGDMP the dump" || len(rt.Ran) != 1 {
		t.Fatalf("stdin %q ran %d", stdin, len(rt.Ran))
	}
}

func TestDrillWrongKeySkips(t *testing.T) {
	d, rt, a := drillSetup(t, counts)
	a.DrillKey = "0000000000000000"
	res, data := runDrill(t, d, a)
	if !res.OK || !strings.HasPrefix(data.Skipped, "key:") || len(rt.Ran) != 0 {
		t.Fatalf("%+v %+v", res, data)
	}
}

func TestDrillLowDiskSkips(t *testing.T) {
	d, rt, a := drillSetup(t, counts)
	stubHost(t, func() (uint64, uint64) { return gb, 10 * gb }, 4*gb)
	res, data := runDrill(t, d, a)
	if !res.OK || !strings.HasPrefix(data.Skipped, "disk:") || !strings.Contains(data.Skipped, "1024 MB") || !strings.Contains(data.Skipped, "2764 MB") {
		t.Fatalf("%+v %+v", res, data)
	}
	if len(rt.Ran) != 0 {
		t.Fatalf("ran %+v", rt.Ran)
	}
}

func TestDrillUnreadableDiskSkips(t *testing.T) {
	d, rt, a := drillSetup(t, counts)
	stubHost(t, func() (uint64, uint64) { return 0, 0 }, 4*gb)
	res, data := runDrill(t, d, a)
	if !res.OK || !strings.HasPrefix(data.Skipped, "disk:") || len(rt.Ran) != 0 {
		t.Fatalf("%+v %+v", res, data)
	}
}

func TestDrillLowMemorySkips(t *testing.T) {
	d, rt, a := drillSetup(t, counts)
	stubHost(t, roomyDisk, 700<<20)
	res, data := runDrill(t, d, a)
	if !res.OK || !strings.HasPrefix(data.Skipped, "memory:") || !strings.Contains(data.Skipped, "700 MB") || len(rt.Ran) != 0 {
		t.Fatalf("%+v %+v", res, data)
	}
}

func TestDrillStopsWhenDiskFallsOrCannotBeRead(t *testing.T) {
	for cause, later := range map[string][2]uint64{
		"stopped: disk below 10 % free":         {5 * gb, 100 * gb},
		"stopped: disk space could not be read": {0, 0},
	} {
		release := make(chan struct{})
		d, _, a := drillSetup(t, func(runtime.ContainerSpec, []byte) (string, int, string, error) {
			<-release
			return "{}", 0, "", nil
		})
		var calls atomic.Int32
		stubHost(t, func() (uint64, uint64) {
			if calls.Add(1) == 1 {
				return 50 * gb, 100 * gb
			}
			return later[0], later[1]
		}, 4*gb)
		old := diskPoll
		diskPoll = 10 * time.Millisecond
		res, _ := runDrill(t, d, a)
		diskPoll = old
		close(release)
		if res.OK || res.Cause != cause {
			t.Fatalf("want %q: %+v", cause, res)
		}
	}
}

func TestDrillSpec(t *testing.T) {
	d, rt, a := drillSetup(t, counts)
	runDrill(t, d, a)
	if len(rt.Ran) != 1 {
		t.Fatalf("ran %d", len(rt.Ran))
	}
	s := rt.Ran[0].Spec
	if s.Network != "" || s.HostNetwork || len(s.Networks) != 0 || s.Labels["yawl.drill"] != "1" || s.Memory != 512<<20 || s.CPU != 1 ||
		s.Image != "pgvector/pgvector:pg17-trixie" || s.Cmd[0] != "sh" || len(s.Mounts) != 0 {
		t.Fatalf("%+v", s)
	}
	if !slices.Contains(s.Env, "POSTGRES_USER=app") || !slices.Contains(s.Env, "COUNT_SQL="+countSQL) {
		t.Fatalf("env %v", s.Env)
	}
	if !strings.Contains(s.Cmd[2], "--no-owner --no-privileges --exit-on-error") || !strings.Contains(s.Cmd[2], "listen_addresses=''") {
		t.Fatalf("script %q", s.Cmd[2])
	}
}

func TestDrillSQLSkipsTempTables(t *testing.T) {
	for name, q := range map[string]string{"baseline": baselineSQL, "count": countSQL} {
		if !strings.Contains(q, "c.relpersistence <> 't'") {
			t.Errorf("%s SQL counts other sessions' temp tables: %s", name, q)
		}
	}
}

func TestDrillMasksStorageSecret(t *testing.T) {
	d, _, a := drillSetup(t, func(runtime.ContainerSpec, []byte) (string, int, string, error) {
		return "", 1, "denied for sk-123456", nil
	})
	res, _ := runDrill(t, d, a)
	if res.OK || strings.Contains(res.Cause, "sk-123456") {
		t.Fatalf("%+v", res)
	}
}

func TestSweepDrillsRemovesLeftovers(t *testing.T) {
	rt := &runtime.Fake{}
	ctx := context.Background()
	leftover, _ := rt.Start(ctx, runtime.ContainerSpec{Image: "pgvector/pgvector:pg17-trixie", Labels: map[string]string{"yawl.drill": "1"}})
	app, _ := rt.Start(ctx, runtime.ContainerSpec{Image: "app", Labels: map[string]string{"yawl.service": "api"}})
	NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{}).SweepDrills(ctx)
	if _, err := rt.Inspect(ctx, leftover); err == nil {
		t.Fatal("drill leftover kept")
	}
	if _, err := rt.Inspect(ctx, app); err != nil {
		t.Fatalf("app removed: %v", err)
	}
}

func TestDrillMemoryCapPerKind(t *testing.T) {
	for _, c := range []struct {
		kind, volume string
		usedMemory   int64
		capMB        int64
	}{
		{"", "", 0, 512}, {"postgres", "", 0, 512}, {"mysql", "", 0, 512}, {"mariadb", "", 0, 512},
		{"mongodb", "", 0, 768}, {"clickhouse", "", 0, 1536},
		{"valkey", "", 1 << 30, 1536}, {"valkey", "", 100 << 20, 512},
		{"web", "uploads", 0, 64},
	} {
		d, rt, a := drillSetup(t, counts)
		a.Kind, a.Volume, a.UsedMemoryBytes = c.kind, c.volume, c.usedMemory
		runDrill(t, d, a)
		if len(rt.Ran) != 1 || rt.Ran[0].Spec.Memory != c.capMB<<20 || rt.Ran[0].Spec.CPU != 1 || rt.Ran[0].Spec.Labels["yawl.drill"] != "1" || rt.Ran[0].Spec.Network != "" {
			t.Fatalf("%s %s: %+v", c.kind, c.volume, rt.Ran)
		}
		d, rt, a = drillSetup(t, counts)
		a.Kind, a.Volume, a.UsedMemoryBytes = c.kind, c.volume, c.usedMemory
		stubHost(t, roomyDisk, uint64(c.capMB+256-1)<<20)
		res, data := runDrill(t, d, a)
		if !res.OK || !strings.HasPrefix(data.Skipped, "memory:") || !strings.Contains(data.Skipped, fmt.Sprintf("needs %d MB", c.capMB+256)) || len(rt.Ran) != 0 {
			t.Fatalf("%s %s: %+v %+v", c.kind, c.volume, res, data)
		}
	}
}

func TestDrillImagePerKind(t *testing.T) {
	for kind, image := range map[string]string{"mysql": "mysql:8.4", "mariadb": "mariadb:11.4", "mongodb": "mongo:8.0",
		"clickhouse": "clickhouse/clickhouse-server:25.8", "valkey": "valkey/valkey:8"} {
		d, rt, a := drillSetup(t, counts)
		a.Kind, a.Version = kind, 8
		runDrill(t, d, a)
		if len(rt.Ran) != 1 || rt.Ran[0].Spec.Image != image || len(rt.Ran[0].Spec.Mounts) != 0 || rt.Ran[0].Spec.Cmd[0] != "sh" {
			t.Fatalf("%s: %+v", kind, rt.Ran)
		}
	}
}

func TestDrillUnknownKindSkipped(t *testing.T) {
	d, rt, a := drillSetup(t, counts)
	a.Kind = "cassandra"
	res, data := runDrill(t, d, a)
	if !res.OK || !strings.HasPrefix(data.Skipped, "kind:") || len(rt.Ran) != 0 {
		t.Fatalf("%+v %+v", res, data)
	}
}

func TestDrillScriptsKeepExpiringDataAndLoadLikeARestore(t *testing.T) {
	for kind, marks := range map[string][]string{
		"mongodb": {"ttlMonitorEnabled=false", "--bind_ip 127.0.0.1"},
		"valkey":  {"--replicaof 127.0.0.1 1", "--port 0", `*LOADING*) : >"$still_loading"`},
		"mysql":   {"--skip-networking"},
	} {
		s, _ := drillSpecFor(proto.DrillArgs{Kind: kind, Version: 8})
		for _, m := range marks {
			if !strings.Contains(s.Cmd[2], m) {
				t.Fatalf("%s script lacks %q", kind, m)
			}
		}
		if load := engines[kind].load; load != nil && !slices.Equal(s.Cmd[4:], load("localhost")) {
			t.Fatalf("%s loads with %v", kind, s.Cmd[4:])
		}
	}
}

func rolesDrill(t *testing.T, rolesSum func([]byte) string) (proto.Result, *runtime.Fake) {
	return rolesDrillOn(t, counts, rolesSum)
}

func rolesDrillOn(t *testing.T, onRun func(runtime.ContainerSpec, []byte) (string, int, string, error), rolesSum func([]byte) string) (proto.Result, *runtime.Fake) {
	t.Helper()
	d, rt, a := drillSetup(t, onRun)
	id, _ := backup.DrillKey(d.DrillDir)
	encrypt := func(s string) []byte {
		var b bytes.Buffer
		w, _ := age.Encrypt(&b, id.Recipient())
		io.WriteString(w, s)
		w.Close()
		return b.Bytes()
	}
	dump, roles := encrypt("PGDMP the dump"), encrypt(ownRoles)
	a.Storage.Endpoint = s3Keys(t, map[string][]byte{"k.dump.age": dump, "k.dump.roles.age": roles})
	a.Key, a.SHA256, a.RolesSHA256 = "k.dump.age", sumOf(dump), rolesSum(roles)
	res, _ := runDrill(t, d, a)
	return res, rt
}

func TestDrillAppliesRolesBeforeTheDump(t *testing.T) {
	res, rt := rolesDrill(t, sumOf)
	if !res.OK || len(rt.Ran) != 1 {
		t.Fatalf("%+v ran %+v", res, rt.Ran)
	}
	head, rest, _ := strings.Cut(string(rt.Ran[0].Stdin), "\n")
	script, dump := rest[:len(rest)-len("PGDMP the dump")], rest[len(rest)-len("PGDMP the dump"):]
	if head != fmt.Sprint(len(script)) || dump != "PGDMP the dump" || !strings.Contains(script, "BEGIN CREATE ROLE reports_reader;") {
		t.Fatalf("stdin %q", rt.Ran[0].Stdin)
	}
	sh := rt.Ran[0].Spec.Cmd[2]
	if apply, restore := strings.Index(sh, "-f "+backup.RolesFile), strings.Index(sh, "pg_restore"); !strings.HasPrefix(sh, "set -e\n"+backup.ReadRoles) || apply < 0 || apply > restore {
		t.Fatalf("script applies roles at %d, restores at %d:\n%s", apply, restore, sh)
	}
}

func TestDrillRefusesChangedRoles(t *testing.T) {
	res, rt := rolesDrill(t, func([]byte) string { return sumOf([]byte("what the backup recorded")) })
	if res.OK || !strings.Contains(res.Cause, "k.dump.roles.age") || !strings.Contains(res.Cause, "changed in storage") || len(rt.Ran) != 0 {
		t.Fatalf("%+v ran %+v", res, rt.Ran)
	}
}

func TestBaselineCountsSmallTablesExactly(t *testing.T) {
	if exactCountBelowRows != 10000 || !strings.Contains(baselineSQL, "CASE WHEN c.reltuples BETWEEN 0 AND 9999 THEN "+countRows+" ELSE c.reltuples::bigint END") ||
		!strings.Contains(countSQL, countRows) {
		t.Fatalf("baseline %s\ncount %s", baselineSQL, countSQL)
	}
}

func TestBaselineStopsOnTheServerToo(t *testing.T) {
	s := postgresBaseline(backup.DB{Image: "pgvector/pgvector:pg17-trixie", Network: "n", Host: "acme-db", Password: "pw-123456"})
	if !slices.Contains(s.Env, "PGOPTIONS=-c statement_timeout=290s -c lock_timeout=5s") || !slices.Contains(s.Env, "PGPASSWORD=pw-123456") ||
		strings.Contains(strings.Join(s.Cmd, " "), "pw-123456") || 290*time.Second >= baselineTimeout {
		t.Fatalf("%+v", s)
	}
}

func TestDrillSaysWhenRolesDidNotApply(t *testing.T) {
	res, _ := rolesDrillOn(t, func(runtime.ContainerSpec, []byte) (string, int, string, error) {
		return "", 97, "psql:/tmp/yawl-roles.sql:6: ERROR:  syntax error\n", nil
	}, sumOf)
	if res.OK || !strings.HasPrefix(res.Cause, "roles apply failed: psql:/tmp/yawl-roles.sql:6: ERROR:  syntax error") {
		t.Fatalf("%+v", res)
	}
	if !strings.Contains(drillScript, backup.ApplyRolesWith("gosu postgres psql -U app -d app")) {
		t.Fatalf("drill script %s", drillScript)
	}
}
