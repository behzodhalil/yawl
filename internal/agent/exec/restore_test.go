package exec

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/behzodhalil/yawl/internal/agent/backup"
	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
	"github.com/behzodhalil/yawl/internal/seal"
)

func s3Serving(t *testing.T, body []byte) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
		w.Header().Set("ETag", `"x"`)
		w.Header().Set("Content-Type", "application/octet-stream")
		if r.Method == "GET" || r.Method == "HEAD" {
			w.Write(body)
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func sumOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestRestoreRefusesSwappedObject(t *testing.T) {
	pub, priv, _ := seal.GenerateKey()
	r, _ := backup.Recipient(pub)
	encrypt := func(s string) []byte {
		var b bytes.Buffer
		w, _ := age.Encrypt(&b, r)
		io.WriteString(w, s)
		w.Close()
		return b.Bytes()
	}
	recorded, planted := sumOf(encrypt("PGDMP the backup")), encrypt("PGDMP planted")
	for _, sum := range []string{recorded, ""} {
		rt := &runtime.Fake{}
		kr, sealTo := keyring(t)
		d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
		d.Keys = kr
		storage := proto.Storage{Endpoint: s3Serving(t, planted), Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk", Insecure: true}
		want := "changed in storage"
		if sum == "" {
			want = "no SHA-256 was recorded"
		}
		for _, k := range []string{"", "mysql"} {
			res := d.Handle(context.Background(), cmd(t, proto.CmdRestore, proto.RestoreArgs{Kind: k, Project: "acme", Env: "production", Name: "acme-db-2", Version: 17,
				Password: sealTo("db-password-123456"), Key: "k", SHA256: sum, RecoveryKey: sealTo(seal.EncodeRecovery(priv)), Storage: storage}))
			if res.OK || !strings.Contains(res.Cause, want) {
				t.Fatalf("database %q, sum %q: %+v", k, sum, res)
			}
		}
		res := d.Handle(context.Background(), cmd(t, proto.CmdRestoreVolume, proto.RestoreVolumeArgs{Project: "acme", Env: "production", Service: "api", Name: "uploads",
			Key: "k", SHA256: sum, RecoveryKey: sealTo(seal.EncodeRecovery(priv)), Storage: storage}))
		if res.OK || !strings.Contains(res.Cause, want) {
			t.Fatalf("volume, sum %q: %+v", sum, res)
		}
		if len(rt.Ran) != 0 {
			t.Fatalf("sum %q ran %+v", sum, rt.Ran)
		}
	}
}

func TestRestoreKeyMasked(t *testing.T) {
	pub, priv, _ := seal.GenerateKey()
	recovery := seal.EncodeRecovery(priv)
	r, _ := backup.Recipient(pub)
	var enc bytes.Buffer
	w, _ := age.Encrypt(&enc, r)
	io.WriteString(w, "PGDMP fake dump")
	w.Close()
	const password = "db-password-123456"
	rt := &runtime.Fake{OnRun: func(s runtime.ContainerSpec, stdin []byte) (string, int, string, error) {
		return "", 1, "pg_restore: error: " + recovery + " " + password, nil
	}}
	kr, sealTo := keyring(t)
	d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
	d.Keys = kr
	res := d.Handle(context.Background(), cmd(t, proto.CmdRestore, proto.RestoreArgs{Project: "acme", Env: "production", Name: "acme-db-2", Version: 17,
		Password: sealTo(password), Key: "k", RecoveryKey: sealTo(recovery),
		SHA256: sumOf(enc.Bytes()), Storage: proto.Storage{Endpoint: s3Serving(t, enc.Bytes()), Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk-123456", Insecure: true}}))
	if res.OK || !strings.Contains(res.Cause, "pg_restore exited 1") {
		t.Fatalf("%+v", res)
	}
	if strings.Contains(res.Cause, recovery) || strings.Contains(res.Cause, password) {
		t.Fatalf("cause carries a secret: %q", res.Cause)
	}
	if got := string(rt.Ran[0].Stdin); got != "PGDMP fake dump" {
		t.Fatalf("pg_restore got %q on stdin", got)
	}
	s := rt.Ran[0].Spec
	if !strings.Contains(strings.Join(s.Cmd, " "), "pg_restore --no-owner --no-privileges --exit-on-error --single-transaction -h acme-db-2 -U app -d app") {
		t.Fatalf("cmd %v", s.Cmd)
	}
	if strings.Contains(d.Keys.Masker().Mask(recovery), "••••") {
		t.Fatal("the recovery key was kept in the agent's lifelong masker")
	}
}

func TestRestoreEmptyRecoveryKey(t *testing.T) {
	kr, sealTo := keyring(t)
	d := NewDispatcher(&runtime.Fake{}, &fakeProxy{}, &fakeBuilder{})
	d.Keys = kr
	res := d.Handle(context.Background(), cmd(t, proto.CmdRestore, proto.RestoreArgs{Project: "acme", Env: "production", Name: "acme-db-2", Version: 17,
		Password: sealTo("db-password-123456"), Key: "k", RecoveryKey: sealTo("  ")}))
	if res.OK || strings.Contains(res.Cause, "••••") || !strings.HasPrefix(res.Cause, "the recovery key does not decode") {
		t.Fatalf("%+v", res)
	}
}

func TestHiderEmptyKeyDoesNotInterleaveMask(t *testing.T) {
	if got := hider("")("disk full").Cause; got != "disk full" {
		t.Fatalf("empty key: %q", got)
	}
	if got := hider("k3y")("bad k3y").Cause; got != "bad ••••" {
		t.Fatalf("key: %q", got)
	}
}

func s3Keys(t *testing.T, objects map[string][]byte) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, found := objects[strings.TrimPrefix(r.URL.Path, "/backups/")]
		if !found {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `<Error><Code>NoSuchKey</Code><Message>no such key</Message></Error>`)
			return
		}
		w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
		w.Header().Set("ETag", `"x"`)
		w.Header().Set("Content-Type", "application/octet-stream")
		if r.Method == "GET" || r.Method == "HEAD" {
			w.Write(body)
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

const ownRoles = "CREATE ROLE reports_reader;\nALTER ROLE reports_reader WITH NOLOGIN;\n"

func rolesRestore(t *testing.T, rolesSum func(roles []byte) string) (proto.Result, *runtime.Fake) {
	return rolesRestoreOn(t, &runtime.Fake{}, rolesSum)
}

func rolesRestoreOn(t *testing.T, rt *runtime.Fake, rolesSum func(roles []byte) string) (proto.Result, *runtime.Fake) {
	t.Helper()
	pub, priv, _ := seal.GenerateKey()
	r, _ := backup.Recipient(pub)
	encrypt := func(s string) []byte {
		var b bytes.Buffer
		w, _ := age.Encrypt(&b, r)
		io.WriteString(w, s)
		w.Close()
		return b.Bytes()
	}
	dump, roles := encrypt("PGDMP the dump"), encrypt(ownRoles)
	const password = "db-password-123456"
	kr, sealTo := keyring(t)
	d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
	d.Keys = kr
	storage := proto.Storage{Endpoint: s3Keys(t, map[string][]byte{"k.dump.age": dump, "k.dump.roles.age": roles}),
		Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk", Insecure: true}
	res := d.Handle(context.Background(), cmd(t, proto.CmdRestore, proto.RestoreArgs{Project: "acme", Env: "production", Name: "acme-db-2", Version: 17,
		Password: sealTo(password), Key: "k.dump.age", SHA256: sumOf(dump), RolesSHA256: rolesSum(roles),
		RecoveryKey: sealTo(seal.EncodeRecovery(priv)), Storage: storage}))
	return res, rt
}

func TestRestoreAppliesRolesBeforeTheDump(t *testing.T) {
	res, rt := rolesRestore(t, sumOf)
	if !res.OK || len(rt.Ran) != 1 {
		t.Fatalf("%+v ran %+v", res, rt.Ran)
	}
	s, stdin := rt.Ran[0].Spec, string(rt.Ran[0].Stdin)
	head, rest, _ := strings.Cut(stdin, "\n")
	script := rest[:len(rest)-len("PGDMP the dump")]
	if head != strconv.Itoa(len(script)) || !strings.HasSuffix(rest, "PGDMP the dump") ||
		!strings.Contains(script, "BEGIN CREATE ROLE reports_reader; yawl_created := yawl_created || 'reports_reader'::text; EXCEPTION WHEN duplicate_object THEN NULL; END;") ||
		!strings.Contains(script, "IF 'reports_reader' = ANY (yawl_created) THEN ALTER ROLE reports_reader WITH NOLOGIN; END IF;") {
		t.Fatalf("stdin %q", stdin)
	}
	c := strings.Join(s.Cmd, " ")
	if s.Cmd[0] != "sh" || !strings.Contains(c, "ON_ERROR_STOP=1") ||
		!strings.HasSuffix(c, "pg_restore --no-owner --no-privileges --exit-on-error --single-transaction -h acme-db-2 -U app -d app") {
		t.Fatalf("cmd %v", s.Cmd)
	}
	if strings.Contains(c, "db-password-123456") || !slices.Contains(s.Env, "PGPASSWORD=db-password-123456") || !slices.Contains(s.Env, "PGHOST=acme-db-2") {
		t.Fatalf("env %v cmd %v", s.Env, s.Cmd)
	}
}

func TestRestoreRefusesChangedRoles(t *testing.T) {
	res, rt := rolesRestore(t, func([]byte) string { return sumOf([]byte("what the backup recorded")) })
	if res.OK || !strings.Contains(res.Cause, "k.dump.roles.age") || !strings.Contains(res.Cause, "changed in storage; nothing was restored") {
		t.Fatalf("%+v", res)
	}
	if len(rt.Ran) != 0 {
		t.Fatalf("ran %+v", rt.Ran)
	}
}

func TestRestoreWithoutRolesUnchanged(t *testing.T) {
	res, rt := rolesRestore(t, func([]byte) string { return "" })
	if !res.OK || len(rt.Ran) != 1 || string(rt.Ran[0].Stdin) != "PGDMP the dump" || rt.Ran[0].Spec.Cmd[0] != "pg_restore" {
		t.Fatalf("%+v ran %+v", res, rt.Ran)
	}
}

func TestRestoreSaysWhenRolesDidNotApply(t *testing.T) {
	rt := &runtime.Fake{OnRun: func(runtime.ContainerSpec, []byte) (string, int, string, error) {
		return "", 97, "psql:/tmp/yawl-roles.sql:6: ERROR:  syntax error at or near \"INHERIT\"\n", nil
	}}
	res, _ := rolesRestoreOn(t, rt, sumOf)
	if res.OK || !strings.HasPrefix(res.Cause, "roles apply failed: psql:/tmp/yawl-roles.sql:6: ERROR:  syntax error") {
		t.Fatalf("%+v", res)
	}
}
