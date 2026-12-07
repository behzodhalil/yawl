//go:build docker

package exec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/moby/moby/client"

	"github.com/behzodhalil/yawl/internal/agent/backup"
	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
)

func TestRehearseOnARealCopy(t *testing.T) {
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
	kr, sealTo := keyring(t)
	d.Keys = kr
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
	storage := proto.Storage{Endpoint: s3Serving(t, enc.Bytes()), Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk", Insecure: true}
	dangling := func(t *testing.T) map[string]bool {
		t.Helper()
		res, err := rt.C.VolumeList(ctx, client.VolumeListOptions{Filters: make(client.Filters).Add("dangling", "true")})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, v := range res.Items {
			out[v.Name] = true
		}
		return out
	}
	rehearse := func(t *testing.T, deploy, script string) (proto.Result, proto.RehearseData) {
		t.Helper()
		before := dangling(t)
		res := d.Handle(ctx, cmd(t, proto.CmdRehearse, proto.RehearseArgs{
			Release: proto.ReleaseArgs{Project: "acme", Env: "production", Service: "api", Image: image, Kind: "worker", Deploy: deploy,
				Cmd: []string{"sh", "-c", script}, Timeout: 2 * time.Minute,
				Vars: []proto.SealedVar{{Key: "DATABASE_URL", Box: sealTo("postgres://app:live@acme-db:5432/app?sslmode=disable")}}},
			Storage: storage,
			Databases: []proto.RehearseDB{{Name: "acme-db", Version: 17, Vars: []string{"DATABASE_URL"}, Key: "k", SHA256: sumOf(enc.Bytes()),
				DrillKey: backup.Fingerprint(id.Recipient()), SizeBytes: int64(dump.Len())}},
		}))
		var data proto.RehearseData
		if res.OK {
			json.Unmarshal(res.Data, &data)
		}
		left, err := rt.List(ctx, map[string]string{rehearsalDeployLabel: deploy})
		if err != nil || len(left) != 0 {
			t.Fatalf("containers left %+v %v", left, err)
		}
		if _, err := rt.C.NetworkInspect(ctx, "yawl-rehearsal-"+deploy, client.NetworkInspectOptions{}); err == nil {
			t.Fatal("the rehearsal network was left behind")
		}
		for v := range dangling(t) {
			if !before[v] {
				t.Fatalf("volume %s was left behind with a copy of the data", v)
			}
		}
		return res, data
	}

	t.Run("lock", func(t *testing.T) {
		res, data := rehearse(t, "dep_rhlock", `psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -c "BEGIN; LOCK TABLE t IN ACCESS EXCLUSIVE MODE; SELECT pg_sleep(1.5); COMMIT;"`)
		if !res.OK || data.Skipped != "" || data.Unmeasured != "" || len(data.Locks) != 1 {
			t.Fatalf("%+v %+v", res, data)
		}
		l := data.Locks[0]
		t.Logf("restore %d ms, release %d ms, lock %+v", data.RestoreMs, data.ReleaseMs, l)
		if l.Database != "acme-db" || l.Table != "public.t" || l.Mode != "AccessExclusiveLock" || l.HeldMs <= 1000 || l.HeldMs > 5000 {
			t.Fatalf("lock %+v", l)
		}
		if data.RestoreMs <= 0 || data.ReleaseMs < 1500 {
			t.Fatalf("%+v", data)
		}
	})

	t.Run("failure", func(t *testing.T) {
		res, _ := rehearse(t, "dep_rhfail", `psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -c "ALTER TABLE missing ADD COLUMN x int"`)
		t.Log(res.Cause)
		if res.OK || !strings.Contains(res.Cause, "exited with code 1 on a copy of acme-db") || !strings.Contains(res.Cause, `relation "missing" does not exist`) {
			t.Fatalf("%+v", res)
		}
	})

	t.Run("host", func(t *testing.T) {
		ln, err := net.Listen("tcp", "0.0.0.0:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		var reached atomic.Int32
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				reached.Add(1)
				c.Close()
			}
		}()
		port := ln.Addr().(*net.TCPAddr).Port
		res, data := rehearse(t, "dep_rhhost", fmt.Sprintf(`gw=$(hostname -i | cut -d' ' -f1 | awk -F. '{print $1"."$2"."$3".1"}')
if timeout 3 bash -c "echo > /dev/tcp/$gw/%d" 2>/dev/null; then echo "reached the host at $gw"; exit 1; fi
echo "cut off from $gw"`, port))
		if !res.OK || data.Skipped != "" || reached.Load() != 0 {
			t.Fatalf("the release reached a listener on the host: %+v %+v, %d connections", res, data, reached.Load())
		}
	})

	t.Run("internet", func(t *testing.T) {
		res, _ := rehearse(t, "dep_rhnet", `psql "postgres://app:x@example.com:5432/app?connect_timeout=5" -c "SELECT 1"`)
		t.Log(res.Cause)
		if res.OK || !strings.Contains(res.Cause, "tried to reach the network") || !strings.Contains(res.Cause, "example.com") || !strings.Contains(res.Cause, "switch rehearsal off for api") {
			t.Fatalf("%+v", res)
		}
	})
}

const rolesSourceScript = `set -e
mkdir -p "$PGDATA"
chown postgres "$PGDATA"
gosu postgres initdb -D "$PGDATA" -U app --auth=trust >/dev/null
gosu postgres pg_ctl -D "$PGDATA" -o "-c listen_addresses=''" -w start >/dev/null
gosu postgres createdb -U app app
gosu postgres psql -q -U app -d app -c "CREATE ROLE auditor NOLOGIN; CREATE ROLE reports_reader; GRANT pg_read_all_data TO reports_reader;
CREATE TABLE accounts (id int); INSERT INTO accounts VALUES (1), (2);
ALTER TABLE accounts ENABLE ROW LEVEL SECURITY;
CREATE POLICY audit ON accounts FOR SELECT TO auditor USING (true);
CREATE POLICY reports_read ON accounts FOR SELECT TO reports_reader USING (true);" >/dev/null
gosu postgres pg_dumpall -U app --roles-only
echo "--yawl-dump--"
gosu postgres pg_dump -U app -d app --format=custom`

func s3Files(t *testing.T, files map[string][]byte) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name, body := range files {
			if strings.HasSuffix(r.URL.Path, "/"+name) {
				w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
				w.Header().Set("ETag", `"x"`)
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Write(body)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func TestRehearseRecreatesPostgresRoles(t *testing.T) {
	ctx := context.Background()
	rt, err := runtime.NewDocker()
	if err != nil {
		t.Fatal(err)
	}
	image := "pgvector/pgvector:pg17-trixie"
	var out bytes.Buffer
	exit, stderr, err := rt.RunOnce(ctx, runtime.ContainerSpec{Image: image, Cmd: []string{"sh", "-c", rolesSourceScript}}, nil, &out)
	if err != nil || exit != 0 {
		t.Fatalf("source exit %d: %s %v", exit, stderr, err)
	}
	roles, dump, found := bytes.Cut(out.Bytes(), []byte("--yawl-dump--\n"))
	if !found || !bytes.Contains(roles, []byte("CREATE ROLE auditor")) {
		t.Fatalf("source output %q", out.Bytes()[:min(out.Len(), 400)])
	}
	d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
	kr, sealTo := keyring(t)
	d.Keys = kr
	d.DrillDir = t.TempDir()
	id, err := backup.DrillKey(d.DrillDir)
	if err != nil {
		t.Fatal(err)
	}
	sealed := func(b []byte) []byte {
		var enc bytes.Buffer
		w, _ := age.Encrypt(&enc, id.Recipient())
		w.Write(b)
		w.Close()
		return enc.Bytes()
	}
	encDump, encRoles := sealed(dump), sealed(roles)
	stubHost(t, roomyDisk, 4*gb)
	storage := proto.Storage{Endpoint: s3Files(t, map[string][]byte{"shop.dump.age": encDump, backup.RolesKey("shop.dump.age"): encRoles}),
		Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk", Insecure: true}
	rehearse := func(deploy, rolesSum string) (proto.Result, proto.RehearseData) {
		res := d.Handle(ctx, cmd(t, proto.CmdRehearse, proto.RehearseArgs{
			Release: proto.ReleaseArgs{Project: "acme", Env: "production", Service: "api", Image: image, Kind: "worker", Deploy: deploy, Timeout: 2 * time.Minute,
				Cmd:  []string{"sh", "-c", `test "$(psql "$DATABASE_URL" -tAc "SELECT count(*) FROM pg_roles WHERE rolname IN ('auditor', 'reports_reader')")" = 2`},
				Vars: []proto.SealedVar{{Key: "DATABASE_URL", Box: sealTo("postgres://app:live@shop-db:5432/app?sslmode=disable")}}},
			Storage: storage,
			Databases: []proto.RehearseDB{{Name: "shop-db", Version: 17, Vars: []string{"DATABASE_URL"}, Key: "shop.dump.age", SHA256: sumOf(encDump),
				DrillKey: backup.Fingerprint(id.Recipient()), SizeBytes: int64(len(dump)), RolesSHA256: rolesSum}},
		}))
		var data proto.RehearseData
		json.Unmarshal(res.Data, &data)
		if left, err := rt.List(ctx, map[string]string{rehearsalDeployLabel: deploy}); err != nil || len(left) != 0 {
			t.Fatalf("containers left %+v %v", left, err)
		}
		return res, data
	}
	if res, data := rehearse("dep_rhnoroles", ""); !res.OK || !strings.Contains(data.Skipped, `role "auditor" does not exist`) {
		t.Fatalf("without the roles: %+v %+v", res, data)
	}
	if res, data := rehearse("dep_rhroles", sumOf(encRoles)); !res.OK || data.Skipped != "" {
		t.Fatalf("with the roles: %+v %+v", res, data)
	}
}
