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

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/moby/moby/client"

	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
	"github.com/behzodhalil/yawl/internal/seal"
)

func realS3(t *testing.T, rt *runtime.Docker, tag string) proto.Storage {
	t.Helper()
	ctx := context.Background()
	s3, err := rt.Start(ctx, runtime.ContainerSpec{Name: "yawl-test-s3-" + tag, Image: "chrislusf/seaweedfs", HostNetwork: true,
		Env: []string{"AWS_ACCESS_KEY_ID=yawltest", "AWS_SECRET_ACCESS_KEY=yawltest-secret"},
		Cmd: []string{"server", "-dir=/data", "-ip=127.0.0.1", "-ip.bind=127.0.0.1", "-s3", "-s3.port=19000",
			"-master.port=19333", "-volume.port=19080", "-filer.port=19888",
			"-master.port.grpc=29333", "-volume.port.grpc=29080", "-filer.port.grpc=29888", "-s3.port.grpc=29000"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.Remove(ctx, s3) })
	storage := proto.Storage{Endpoint: "127.0.0.1:19000", Bucket: "backups", Region: "us-east-1", AccessKey: "yawltest", SecretKey: "yawltest-secret", Insecure: true}
	mc, err := minio.New(storage.Endpoint, &minio.Options{Creds: credentials.NewStaticV4(storage.AccessKey, storage.SecretKey, ""), Region: storage.Region})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		if err := mc.MakeBucket(ctx, "backups", minio.MakeBucketOptions{Region: "us-east-1"}); err == nil {
			return storage
		} else if time.Now().After(deadline) {
			t.Fatalf("s3: %v", err)
		}
	}
}

func TestPostgresRolesRideAlongWithTheDump(t *testing.T) {
	ctx := context.Background()
	rt, err := runtime.NewDocker()
	if err != nil {
		t.Fatal(err)
	}
	kr, sealTo := keyring(t)
	d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
	d.Keys = kr
	d.DrillDir = t.TempDir()
	tag := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	project := "t" + tag
	storage := realS3(t, rt, tag)
	network := "yawl-" + project + "-production"
	t.Cleanup(func() { rt.C.NetworkRemove(ctx, network, client.NetworkRemoveOptions{}) })
	recPub, recPriv, _ := seal.GenerateKey()
	ensure := func(name string) string {
		a, _, _ := ensureArgs(t, "")
		a.Project, a.Name, a.RecoveryPubkey = project, name, recPub.String()
		container, volume, _, _ := dbNames("", project, "production", name, 17)
		t.Cleanup(func() {
			rt.Remove(ctx, container)
			rt.C.VolumeRemove(ctx, volume, client.VolumeRemoveOptions{Force: true})
		})
		res := d.Handle(ctx, cmd(t, proto.CmdEnsureDatabase, a))
		if !res.OK {
			t.Fatalf("ensure %s: %+v", name, res)
		}
		var data proto.EnsureDatabaseData
		json.Unmarshal(res.Data, &data)
		return data.PasswordBox
	}
	psql := func(host, box, sql string) string {
		pw, _ := kr.Open(box)
		var out bytes.Buffer
		for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(500 * time.Millisecond) {
			out.Reset()
			exit, stderr, err := rt.RunOnce(ctx, runtime.ContainerSpec{Image: "postgres:17", Network: network, Env: []string{"PGPASSWORD=" + string(pw)},
				Cmd: []string{"psql", "-h", host, "-U", "app", "-d", "app", "-tAc", sql}}, nil, &out)
			if err == nil && exit == 0 {
				return strings.TrimSpace(out.String())
			}
			if time.Now().After(deadline) {
				t.Fatalf("psql %s %q: exit %d %s %v", host, sql, exit, stderr, err)
			}
		}
	}
	srcBox := ensure("shop-db")
	psql("shop-db", srcBox, `CREATE ROLE reports_reader; CREATE ROLE auditor NOLOGIN; GRANT pg_read_all_data TO reports_reader;
CREATE TABLE accounts (id int); INSERT INTO accounts VALUES (1), (2); ANALYZE accounts;
CREATE TABLE fresh (id int); INSERT INTO fresh VALUES (1);
ALTER TABLE accounts ENABLE ROW LEVEL SECURITY;
CREATE POLICY reports_read ON accounts FOR SELECT TO reports_reader USING (true);
CREATE POLICY audit ON accounts FOR SELECT TO auditor USING (true);
CREATE TABLE queue (id int); INSERT INTO queue SELECT generate_series(1, 5); ANALYZE queue; DELETE FROM queue;`)
	if est := psql("shop-db", srcBox, "SELECT reltuples::bigint FROM pg_class WHERE relname = 'queue'"); est != "5" {
		t.Fatalf("queue estimate %s, want the stale 5", est)
	}
	res := d.Handle(ctx, cmd(t, proto.CmdBackup, proto.BackupArgs{Project: project, Env: "production", Name: "shop-db", Version: 17,
		Password: srcBox, Storage: storage, Key: "shop.dump.age", RecoveryPubkey: recPub.String(), Drill: true}))
	var bak proto.BackupData
	if json.Unmarshal(res.Data, &bak); !res.OK || len(bak.RolesSHA256) != 64 || bak.Stats == nil {
		t.Fatalf("backup: %+v %+v", res, bak)
	}
	if !maps.Equal(bak.Stats.Tables, map[string]int64{"public.accounts": 2, "public.queue": 0, "public.fresh": -1}) {
		t.Fatalf("baseline %v", bak.Stats.Tables)
	}

	newBox := ensure("shop-db-2")
	restore := func(rolesSum string) proto.Result {
		return d.Handle(ctx, cmd(t, proto.CmdRestore, proto.RestoreArgs{Project: project, Env: "production", Name: "shop-db-2", Version: 17,
			Password: newBox, Storage: storage, Key: "shop.dump.age", SHA256: bak.SHA256, RolesSHA256: rolesSum, RecoveryKey: sealTo(seal.EncodeRecovery(recPriv))}))
	}
	if res := restore(""); res.OK || !strings.Contains(res.Cause, `role "auditor" does not exist`) {
		t.Fatalf("restore without roles: %+v", res)
	}
	if res := restore(strings.Repeat("0", 64)); res.OK || !strings.Contains(res.Cause, "shop.dump.roles.age") || !strings.Contains(res.Cause, "changed in storage") {
		t.Fatalf("restore with a changed roles object: %+v", res)
	}
	if n := psql("shop-db-2", newBox, "SELECT count(*) FROM pg_roles WHERE rolname = 'reports_reader'"); n != "0" {
		t.Fatalf("a roles object that did not check out was applied: %s", n)
	}
	psql("shop-db-2", newBox, "CREATE ROLE auditor LOGIN CONNECTION LIMIT 3")
	if res := restore(bak.RolesSHA256); !res.OK {
		t.Fatalf("restore with roles: %+v", res)
	}
	if got := psql("shop-db-2", newBox, "SELECT rolcanlogin || ' ' || rolconnlimit FROM pg_roles WHERE rolname = 'auditor'"); got != "true 3" {
		t.Fatalf("the existing role was altered: %s", got)
	}
	if got := psql("shop-db-2", newBox, "SELECT pg_has_role('reports_reader', 'pg_read_all_data', 'MEMBER') || ' ' || (SELECT count(*) FROM accounts) || ' ' || "+
		"(SELECT string_agg(policyname, ',' ORDER BY policyname) FROM pg_policies)"); got != "true 2 audit,reports_read" {
		t.Fatalf("restored %s", got)
	}

	stubHost(t, roomyDisk, 8*gb)
	drill := func(rolesSum string) (proto.Result, proto.DrillData) {
		res := d.Handle(ctx, cmd(t, proto.CmdDrill, proto.DrillArgs{Project: project, Env: "production", Name: "shop-db", Version: 17, Storage: storage,
			Key: "shop.dump.age", SHA256: bak.SHA256, DrillKey: bak.DrillKey, DBSizeBytes: bak.Stats.SizeBytes, RolesSHA256: rolesSum}))
		var data proto.DrillData
		json.Unmarshal(res.Data, &data)
		return res, data
	}
	if res, _ := drill(""); res.OK || !strings.Contains(res.Cause, `role "auditor" does not exist`) {
		t.Fatalf("drill without roles: %+v", res)
	}
	if res, data := drill(bak.RolesSHA256); !res.OK || data.Skipped != "" || !maps.Equal(data.Rows, map[string]int64{"public.accounts": 2, "public.queue": 0, "public.fresh": 1}) {
		t.Fatalf("drill with roles: %+v %+v, baseline %v", res, data, bak.Stats.Tables)
	}
	if left, err := rt.List(ctx, map[string]string{drillLabel: "1"}); err != nil || len(left) != 0 {
		t.Fatalf("left %+v %v", left, err)
	}
}
