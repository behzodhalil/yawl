//go:build docker

package exec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/moby/moby/client"

	"github.com/behzodhalil/yawl/internal/agent/backup"
	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
	"github.com/behzodhalil/yawl/internal/seal"
)

const sourceDumpScript = `set -e
mkdir -p "$PGDATA"
chown postgres "$PGDATA"
gosu postgres initdb -D "$PGDATA" -U app --auth=trust >/dev/null
gosu postgres pg_ctl -D "$PGDATA" -o "-c listen_addresses=''" -w start >/dev/null
gosu postgres createdb -U app app
gosu postgres psql -q -U app -d app -c "CREATE EXTENSION vector; CREATE TABLE t (id int, v vector(3)); INSERT INTO t VALUES (1, '[1,2,3]'), (2, '[4,5,6]'), (3, '[7,8,9]')" >/dev/null
gosu postgres pg_dump -U app -d app --format=custom`

func TestDrillRestoresRealDump(t *testing.T) {
	ctx := context.Background()
	rt, err := runtime.NewDocker()
	if err != nil {
		t.Fatal(err)
	}
	image := "pgvector/pgvector:pg17-trixie"
	var dump bytes.Buffer
	exit, stderr, err := rt.RunOnce(ctx, runtime.ContainerSpec{Image: image, Cmd: []string{"sh", "-c", sourceDumpScript}}, nil, &dump)
	if err != nil || exit != 0 {
		t.Fatalf("source dump exit %d: %s %v", exit, stderr, err)
	}
	d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
	d.Keys, _ = keyring(t)
	d.DrillDir = t.TempDir()
	id, err := backup.DrillKey(d.DrillDir)
	if err != nil {
		t.Fatal(err)
	}
	var enc bytes.Buffer
	w, _ := age.Encrypt(&enc, id.Recipient())
	w.Write(dump.Bytes())
	w.Close()
	stubHost(t, roomyDisk, 4*gb)
	res := d.Handle(ctx, cmd(t, proto.CmdDrill, proto.DrillArgs{Project: "acme", Env: "production", Name: "acme-db", Version: 17,
		Storage: proto.Storage{Endpoint: s3Serving(t, enc.Bytes()), Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk", Insecure: true},
		Key:     "k", SHA256: sumOf(enc.Bytes()), DrillKey: backup.Fingerprint(id.Recipient()), DBSizeBytes: int64(dump.Len())}))
	var data proto.DrillData
	json.Unmarshal(res.Data, &data)
	if !res.OK || data.Skipped != "" || data.Rows["public.t"] != 3 || len(data.Rows) != 1 {
		t.Fatalf("%+v %+v", res, data)
	}
	left, err := rt.List(ctx, map[string]string{drillLabel: "1"})
	if err != nil || len(left) != 0 {
		t.Fatalf("left %+v %v", left, err)
	}
}

type liveDB struct {
	t                          *testing.T
	rt                         *runtime.Docker
	d                          *Dispatcher
	kind, host, network, image string
	pw, volume                 string
}

func ensureLive(t *testing.T, kind string, version int) liveDB {
	t.Helper()
	ctx := context.Background()
	rt, err := runtime.NewDocker()
	if err != nil {
		t.Fatal(err)
	}
	kr, _ := keyring(t)
	d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
	d.Keys = kr
	d.DrillDir = t.TempDir()
	project := fmt.Sprintf("t%d", time.Now().UnixNano()%1_000_000)
	a, _, _ := ensureArgs(t, "")
	a.Kind, a.Project, a.Name, a.Version = kind, project, "live-db", version
	container, volume, network, image := dbNames(kind, project, "production", a.Name, version)
	t.Cleanup(func() {
		rt.Remove(ctx, container)
		rt.C.VolumeRemove(ctx, volume, client.VolumeRemoveOptions{Force: true})
		rt.C.NetworkRemove(ctx, network, client.NetworkRemoveOptions{})
	})
	res := d.Handle(ctx, cmd(t, proto.CmdEnsureDatabase, a))
	if !res.OK {
		t.Fatalf("ensure %s: %+v", kind, res)
	}
	var data proto.EnsureDatabaseData
	json.Unmarshal(res.Data, &data)
	pw, _ := kr.Open(data.PasswordBox)
	return liveDB{t: t, rt: rt, d: d, kind: kind, host: a.Name, network: network, image: image, pw: string(pw), volume: volume}
}

func (l liveDB) run(stdin []byte, args ...string) []byte {
	l.t.Helper()
	var out bytes.Buffer
	exit, stderr, err := l.rt.RunOnce(context.Background(), clientSpec(engines[l.kind], l.image, l.network, l.host, l.pw, args), bytes.NewReader(stdin), &out)
	if err != nil || exit != 0 {
		l.t.Fatalf("%.120v: exit %d %s %v", args, exit, stderr, err)
	}
	return out.Bytes()
}

func (l liveDB) baselineAndDump() (*proto.DBStats, []byte) {
	l.t.Helper()
	e := engines[l.kind]
	base := l.d.baseline(context.Background(), clientSpec(e, l.image, l.network, l.host, l.pw, drillRecipes[l.kind].baseline(l.host)), l.host)
	if base == nil {
		l.t.Fatalf("%s: no baseline", l.kind)
	}
	return base, l.run(nil, e.dump(l.host)...)
}

func drillPlain(t *testing.T, d *Dispatcher, a proto.DrillArgs, plain []byte) (proto.Result, proto.DrillData) {
	t.Helper()
	ctx := context.Background()
	id, err := backup.DrillKey(d.DrillDir)
	if err != nil {
		t.Fatal(err)
	}
	var enc bytes.Buffer
	w, _ := age.Encrypt(&enc, id.Recipient())
	w.Write(plain)
	w.Close()
	stubHost(t, roomyDisk, 8*gb)
	a.Project, a.Env, a.Name = "drill", "production", "copy"
	a.Storage = proto.Storage{Endpoint: s3Serving(t, enc.Bytes()), Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk", Insecure: true}
	a.Key, a.SHA256, a.DrillKey = "k", sumOf(enc.Bytes()), backup.Fingerprint(id.Recipient())
	res := d.Handle(ctx, cmd(t, proto.CmdDrill, a))
	var data proto.DrillData
	json.Unmarshal(res.Data, &data)
	rt, err := runtime.NewDocker()
	if err != nil {
		t.Fatal(err)
	}
	if left, err := rt.List(ctx, map[string]string{drillLabel: "1"}); err != nil || len(left) != 0 {
		t.Fatalf("left %+v %v", left, err)
	}
	return res, data
}

func wantRows(t *testing.T, kind string, res proto.Result, data proto.DrillData, base *proto.DBStats, want map[string]int64) {
	t.Helper()
	if !res.OK || data.Skipped != "" || !maps.Equal(data.Rows, want) {
		t.Fatalf("%s: %+v %+v, want rows %v", kind, res, data, want)
	}
	for name := range base.Tables {
		if _, ok := data.Rows[name]; !ok {
			t.Fatalf("%s: baseline %s not in the restored rows %v", kind, name, data.Rows)
		}
	}
	if len(base.Tables) != len(want) {
		t.Fatalf("%s: baseline tables %v, want %v", kind, base.Tables, want)
	}
}

func TestDrillRestoresRealMySQL(t *testing.T) {
	for _, kind := range []string{"mysql", "mariadb"} {
		l := ensureLive(t, kind, 8)
		client := engines[kind].load(l.host)[0]
		l.run(nil, client, "-h", l.host, "-u", "app", "app", "-e",
			"CREATE TABLE notes (id INT PRIMARY KEY, body TEXT); INSERT INTO notes VALUES (1, 'a'), (2, 'b'), (3, 'c'); "+
				"CREATE TABLE `Order` (id INT); CREATE VIEW recent AS SELECT * FROM notes")
		if kind == "mariadb" {
			l.run(nil, client, "-h", l.host, "-u", "app", "app", "-e", "CREATE TRIGGER notes_stamp BEFORE INSERT ON notes FOR EACH ROW SET NEW.body = CONCAT(NEW.body, '!')")
		}
		base, dump := l.baselineAndDump()
		if base.Tables["app.notes"] <= 0 || base.SizeBytes <= 0 {
			t.Fatalf("%s: baseline %+v", kind, base)
		}
		res, data := drillPlain(t, l.d, proto.DrillArgs{Kind: kind, Version: 8, DBSizeBytes: base.SizeBytes}, dump)
		wantRows(t, kind, res, data, base, map[string]int64{"app.notes": 3, "app.Order": 0})
	}
}

func TestDrillRevealsMySQLRestoreThatFails(t *testing.T) {
	rt, err := runtime.NewDocker()
	if err != nil {
		t.Fatal(err)
	}
	d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
	d.Keys, _ = keyring(t)
	d.DrillDir = t.TempDir()
	dump := []byte("CREATE TABLE t (id INT);\nCREATE TRIGGER t_stamp BEFORE INSERT ON t FOR EACH ROW SET NEW.id = NEW.id + 1;\n")
	res, _ := drillPlain(t, d, proto.DrillArgs{Kind: "mysql", Version: 8}, dump)
	if res.OK || !strings.Contains(res.Cause, "1419") {
		t.Fatalf("%+v", res)
	}
}

func TestDrillRestoresEmptyMySQL(t *testing.T) {
	l := ensureLive(t, "mysql", 8)
	base, dump := l.baselineAndDump()
	res, data := drillPlain(t, l.d, proto.DrillArgs{Kind: "mysql", Version: 8, DBSizeBytes: base.SizeBytes}, dump)
	wantRows(t, "mysql", res, data, base, map[string]int64{})
}

func TestDrillRestoresRealMongo(t *testing.T) {
	l := ensureLive(t, "mongodb", 8)
	l.run(nil, mongoShell(`const a = db.getSiblingDB("app");
a.notes.insertMany([{n: 1}, {n: 2}, {n: 3}]);
a.sessions.createIndex({at: 1}, {expireAfterSeconds: 3600});
a.sessions.insertMany([{at: new Date()}, {at: new Date()}]);
a.createView("recent", "notes", []);
db.adminCommand({setParameter: 1, ttlMonitorEnabled: false});
a.expired.createIndex({at: 1}, {expireAfterSeconds: 1});
a.expired.insertMany([{at: new Date(0)}, {at: new Date(Date.now() - 86400000)}]);
db.getSiblingDB("shop").createCollection("empty");`)...)
	base, dump := l.baselineAndDump()
	if base.Tables["app.notes"] != 3 || base.SizeBytes <= 0 {
		t.Fatalf("baseline %+v", base)
	}
	res, data := drillPlain(t, l.d, proto.DrillArgs{Kind: "mongodb", Version: 8, DBSizeBytes: base.SizeBytes}, dump)
	wantRows(t, "mongodb", res, data, base, map[string]int64{"app.notes": 3, "app.sessions": 2, "app.expired": 2, "shop.empty": 0})
}

func TestDrillScratchServerWaitIsBounded(t *testing.T) {
	rt, err := runtime.NewDocker()
	if err != nil {
		t.Fatal(err)
	}
	script := drillPrelude + "up_within_seconds=2\necho booting >\"$log\"\nsleep 60 &\nup $! false\necho reached\n"
	var out bytes.Buffer
	start := time.Now()
	exit, stderr, err := rt.RunOnce(context.Background(), runtime.ContainerSpec{Image: volumeDrillImage, Cmd: []string{"sh", "-c", script}}, nil, &out)
	if err != nil || exit != 1 || out.String() != "" || !strings.Contains(stderr, "booting") || !strings.Contains(stderr, "not up after 2 s") || time.Since(start) > 30*time.Second {
		t.Fatalf("exit %d out %q stderr %q err %v after %v", exit, out.String(), stderr, err, time.Since(start))
	}
	loading := drillPrelude + "up_within_seconds=2\nready=$(($(date +%s) + 5))\n" +
		"probe() { [ \"$(date +%s)\" -ge \"$ready\" ] && return 0; : >\"$still_loading\"; return 1; }\nsleep 60 &\nup $! probe\necho reached\n"
	out.Reset()
	exit, stderr, err = rt.RunOnce(context.Background(), runtime.ContainerSpec{Image: volumeDrillImage, Cmd: []string{"sh", "-c", loading}}, nil, &out)
	if err != nil || exit != 0 || out.String() != "reached\n" {
		t.Fatalf("loading: exit %d out %q stderr %q err %v", exit, out.String(), stderr, err)
	}
}

func TestDrillRestoresRealClickHouse(t *testing.T) {
	l := ensureLive(t, "clickhouse", 25)
	l.run(nil, "clickhouse-client", "--host", l.host, "--user", "app", "--database", "app", "--multiquery", "--query",
		`CREATE TABLE events (id UInt32) ENGINE = MergeTree ORDER BY id;
INSERT INTO events VALUES (1), (2), (3);
CREATE TABLE empty (id UInt32) ENGINE = MergeTree ORDER BY id;
CREATE TABLE "we""ird" (id UInt32) ENGINE = ReplacingMergeTree ORDER BY id;
INSERT INTO "we""ird" VALUES (7);
CREATE TABLE scratch (id UInt32) ENGINE = Log;
CREATE MATERIALIZED VIEW per_id ENGINE = SummingMergeTree ORDER BY id AS SELECT id, count() AS c FROM events GROUP BY id;`)
	base, dump := l.baselineAndDump()
	if base.Tables["app.events"] != 3 || base.SizeBytes <= 0 {
		t.Fatalf("baseline %+v", base)
	}
	res, data := drillPlain(t, l.d, proto.DrillArgs{Kind: "clickhouse", Version: 25, DBSizeBytes: base.SizeBytes}, dump)
	wantRows(t, "clickhouse", res, data, base, map[string]int64{"app.events": 3, "app.empty": 0, `app.we"ird`: 1})
}

func TestDrillRestoresRealValkey(t *testing.T) {
	ctx := context.Background()
	l := ensureLive(t, "valkey", 8)
	set := time.Now()
	var reply bytes.Buffer
	exit, stderr, err := l.rt.RunOnce(ctx, runtime.ContainerSpec{Image: l.image, Network: l.network, Cmd: []string{"valkey-cli", "-h", l.host, "-a", l.pw, "--no-auth-warning",
		"EVAL", "for i = 1, 60 do server.call('SET', 'k' .. i, 'v') end for i = 1, 40 do server.call('SET', 's' .. i, 'v', 'PX', 20000) end return 1", "0"}}, nil, &reply)
	if err != nil || exit != 0 || strings.TrimSpace(reply.String()) != "1" {
		t.Fatalf("EVAL %q exit %d %s %v", reply.String(), exit, stderr, err)
	}
	base := l.d.baseline(ctx, valkeyBaseline(l.image, l.network, l.host, l.pw), l.host)
	if base == nil || base.Tables["keys"] != 100 || base.UsedMemory <= 0 {
		t.Fatalf("baseline %+v", base)
	}
	var tarball bytes.Buffer
	if exit, stderr, err := l.rt.RunOnce(ctx, backup.VolumeDumpSpec(l.volume), nil, &tarball); err != nil || exit != 0 {
		t.Fatalf("tar exit %d %s %v", exit, stderr, err)
	}
	time.Sleep(time.Until(set.Add(22 * time.Second)))
	res, data := drillPlain(t, l.d, proto.DrillArgs{Kind: "valkey", Version: 8, UsedMemoryBytes: base.UsedMemory, DBSizeBytes: int64(tarball.Len())}, tarball.Bytes())
	wantRows(t, "valkey", res, data, base, map[string]int64{"keys": 100})
}

func TestDrillRestoresRealVolume(t *testing.T) {
	ctx := context.Background()
	rt, err := runtime.NewDocker()
	if err != nil {
		t.Fatal(err)
	}
	d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
	d.Keys, _ = keyring(t)
	d.DrillDir = t.TempDir()
	project := fmt.Sprintf("t%d", time.Now().UnixNano()%1_000_000)
	for name, fill := range map[string]string{
		"uploads": "mkdir -p a/b && printf hello >a/b/one.txt && : >empty && ln a/b/one.txt hard && ln -s a/b/one.txt soft && head -c 100000 /dev/urandom >big.bin",
		"blank":   "true",
	} {
		vol, err := proto.VolumeName(project, "production", "web", name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { rt.C.VolumeRemove(ctx, vol, client.VolumeRemoveOptions{Force: true}) })
		if exit, stderr, err := rt.RunOnce(ctx, runtime.ContainerSpec{Image: "alpine:3", Mounts: []runtime.Mount{{Source: vol, Target: "/data", Volume: true}},
			Cmd: []string{"sh", "-c", "cd /data && " + fill}}, nil, nil); err != nil || exit != 0 {
			t.Fatalf("%s: fill exit %d %s %v", name, exit, stderr, err)
		}
		pub, _, _ := seal.GenerateKey()
		res := d.Handle(ctx, cmd(t, proto.CmdBackupVolume, proto.BackupVolumeArgs{Project: project, Env: "production", Service: "web", Name: name,
			Key: "k", RecoveryPubkey: pub.String(), Drill: true,
			Storage: proto.Storage{Endpoint: s3Complete(t, false), Bucket: "backups", Region: "us-east-1", AccessKey: "a", SecretKey: "s", Insecure: true}}))
		var bak proto.BackupData
		json.Unmarshal(res.Data, &bak)
		if !res.OK || bak.Stats == nil {
			t.Fatalf("%s: backup %+v %+v", name, res, bak)
		}
		var tarball bytes.Buffer
		if exit, stderr, err := rt.RunOnce(ctx, backup.VolumeDumpSpec(vol), nil, &tarball); err != nil || exit != 0 {
			t.Fatalf("%s: tar exit %d %s %v", name, exit, stderr, err)
		}
		dres, data := drillPlain(t, d, proto.DrillArgs{Kind: "web", Volume: name, DBSizeBytes: bak.Stats.SizeBytes}, tarball.Bytes())
		want := map[string]int64{"files": 0, "bytes": 0}
		if name == "uploads" {
			want = map[string]int64{"files": 3, "bytes": 100005}
		}
		if !maps.Equal(bak.Stats.Tables, want) {
			t.Fatalf("%s: backup counted %v, want %v", name, bak.Stats.Tables, want)
		}
		wantRows(t, name, dres, data, bak.Stats, want)
	}
}
