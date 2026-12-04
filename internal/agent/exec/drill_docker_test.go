//go:build docker

package exec

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"filippo.io/age"

	"github.com/behzodhalil/yawl/internal/agent/backup"
	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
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
