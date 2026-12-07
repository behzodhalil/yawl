package exec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/behzodhalil/yawl/internal/agent/backup"
	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
)

func TestLockWatchKeepsLongestRunAndStrongestMode(t *testing.T) {
	w := newLockWatch()
	users := [][2]string{{"public.users", "ShareLock"}}
	for at := int64(0); at <= 1500; at += 100 {
		held := users
		if at == 700 {
			held = [][2]string{{"public.users", "AccessExclusiveLock"}, {"public.users", "RowExclusiveLock"}}
		}
		w.tick(at, held)
	}
	w.tick(1600, nil)
	w.tick(1700, [][2]string{{"public.orders", "ExclusiveLock"}})
	w.tick(1900, nil)
	w.tick(2000, [][2]string{{"public.orders", "ExclusiveLock"}, {"public.audit", "RowExclusiveLock"}})
	w.end()
	got := w.locks("acme-db")
	want := []proto.TableLock{
		{Database: "acme-db", Table: "public.users", Mode: "AccessExclusiveLock", HeldMs: 1600},
		{Database: "acme-db", Table: "public.orders", Mode: "ExclusiveLock", HeldMs: 200},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("locks %+v\nwant  %+v", got, want)
	}
}

func TestLockWatchReadsPollerLines(t *testing.T) {
	w := newLockWatch()
	fmt.Fprintf(w, "%s\n", `{"at": 1000, "locks": [["public.t", "AccessExclusiveLock"]]}`)
	select {
	case <-w.first:
	default:
		t.Fatal("the first tick was not signalled")
	}
	fmt.Fprint(w, `{"at": 2200, "locks": [["public.t", "AccessExclusiveLock"]]}`+"\n"+`psql: warning`+"\n"+`{"at": 2300, `)
	fmt.Fprint(w, `"locks": []}`+"\n")
	w.end()
	if got := w.locks("db"); len(got) != 1 || got[0].HeldMs != 1300 || got[0].Table != "public.t" {
		t.Fatalf("%+v", got)
	}
}

func TestNetworkLine(t *testing.T) {
	for out, want := range map[string]string{
		"Running migrations\npsql: error: could not translate host name \"api.stripe.com\" to address: Name or service not known\n": `psql: error: could not translate host name "api.stripe.com" to address: Name or service not known`,
		"Error: getaddrinfo ENOTFOUND hooks.slack.com":                      "Error: getaddrinfo ENOTFOUND hooks.slack.com",
		"wget: bad address 'example.com'":                                   "wget: bad address 'example.com'",
		"dial tcp 10.0.0.9:6379: connect: network is unreachable":           "dial tcp 10.0.0.9:6379: connect: network is unreachable",
		"ERROR:  relation \"missing\" does not exist":                       "",
		"curl: (6) Could not resolve host: example.com\nexit 6":             "curl: (6) Could not resolve host: example.com",
		"socket.gaierror: [Errno -3] Temporary failure in name resolution":  "socket.gaierror: [Errno -3] Temporary failure in name resolution",
		"redis: dial tcp: lookup acme-cache on 127.0.0.11:53: no such host": "redis: dial tcp: lookup acme-cache on 127.0.0.11:53: no such host",
	} {
		if got := networkLine(out); got != want {
			t.Errorf("networkLine(%q) = %q, want %q", out, got, want)
		}
	}
}

const pollerTicks = `{"at": 1000, "locks": [["public.users", "AccessExclusiveLock"]]}
{"at": 7000, "locks": [["public.users", "AccessExclusiveLock"]]}
{"at": 7100, "locks": []}
`

type rehearsal struct {
	d       *Dispatcher
	rt      *runtime.Fake
	args    proto.RehearseArgs
	restore func() (string, int, string, error)
	release func(runtime.ContainerSpec) (string, int, string, error)
}

func (r *rehearsal) run(t *testing.T) (proto.Result, proto.RehearseData) {
	t.Helper()
	res := r.d.Handle(context.Background(), cmd(t, proto.CmdRehearse, r.args))
	var data proto.RehearseData
	if res.OK {
		if err := json.Unmarshal(res.Data, &data); err != nil {
			t.Fatal(err)
		}
	}
	return res, data
}

func rehearseSetup(t *testing.T) *rehearsal {
	t.Helper()
	r := &rehearsal{
		restore: func() (string, int, string, error) { return "{}\n", 0, "", nil },
		release: func(runtime.ContainerSpec) (string, int, string, error) { return "migrated\n", 0, "", nil },
	}
	r.rt = &runtime.Fake{OnRun: func(s runtime.ContainerSpec, in []byte) (string, int, string, error) {
		switch {
		case s.Name == "yawl-rehearsal-dep_1-release":
			return r.release(s)
		case strings.Contains(strings.Join(s.Cmd, " "), "pg_restore"):
			return r.restore()
		case slices.ContainsFunc(s.Env, func(e string) bool { return strings.HasPrefix(e, "LOCK_SQL=") }):
			return pollerTicks, 0, "", nil
		}
		return "", 1, "unexpected container", nil
	}}
	kr, sealTo := keyring(t)
	r.d = NewDispatcher(r.rt, &fakeProxy{}, &fakeBuilder{})
	r.d.Keys = kr
	r.d.DrillDir = t.TempDir()
	id, err := backup.DrillKey(r.d.DrillDir)
	if err != nil {
		t.Fatal(err)
	}
	var enc bytes.Buffer
	w, _ := age.Encrypt(&enc, id.Recipient())
	io.WriteString(w, "PGDMP the dump")
	w.Close()
	stubHost(t, roomyDisk, 4*gb)
	r.args = proto.RehearseArgs{
		Release: proto.ReleaseArgs{CPUCores: 0.5, MemoryBytes: 256 << 20, Project: "acme", Env: "production", Service: "api", Image: "yawl/acme-production-api:dep_1", Kind: "web",
			Deploy: "dep_1", Port: 10000, Cmd: []string{"/app/migrate", "up"}, Timeout: time.Minute, Networks: []string{"yawl-acme-staging"},
			Vars:    []proto.SealedVar{{Key: "DATABASE_URL", Box: sealTo("postgres://app:live-secret@acme-db:5432/app?sslmode=disable")}, {Key: "GREETING", Box: sealTo("hi")}},
			Volumes: []proto.Volume{{Name: "uploads", Path: "/app/uploads"}}},
		Storage: proto.Storage{Endpoint: s3Serving(t, enc.Bytes()), Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk-123456", Insecure: true},
		Databases: []proto.RehearseDB{{Name: "acme-db", Version: 17, Vars: []string{"DATABASE_URL"}, Key: "k", SHA256: sumOf(enc.Bytes()),
			DrillKey: backup.Fingerprint(id.Recipient()), SizeBytes: int64(gb)}},
	}
	return r
}

func (r *rehearsal) ran(name string) []runtime.Run {
	var out []runtime.Run
	for _, run := range r.rt.Ran {
		if run.Spec.Name == name {
			out = append(out, run)
		}
	}
	return out
}

func (r *rehearsal) cleanedUp(t *testing.T) {
	t.Helper()
	if len(r.rt.States) != 0 {
		t.Fatalf("scratch containers left: %+v", r.rt.States)
	}
	if !slices.ContainsFunc(r.rt.NetsRemoved, func(l map[string]string) bool { return l["yawl.rehearsal.deploy"] == "dep_1" }) {
		t.Fatalf("network not removed: %+v", r.rt.NetsRemoved)
	}
}

func TestRehearseRunsReleaseOnTheCopy(t *testing.T) {
	r := rehearseSetup(t)
	res, data := r.run(t)
	if !res.OK || data.Skipped != "" {
		t.Fatalf("%+v %+v", res, data)
	}
	want := []proto.TableLock{{Database: "acme-db", Table: "public.users", Mode: "AccessExclusiveLock", HeldMs: 6100}}
	if !slices.Equal(data.Locks, want) || data.RestoreMs < 0 || data.ReleaseMs < 0 || data.Unmeasured != "" {
		t.Fatalf("%+v", data)
	}
	if !slices.Equal(r.rt.Internal, []string{"yawl-rehearsal-dep_1"}) {
		t.Fatalf("networks %v", r.rt.Internal)
	}
	db := r.rt.Started[0]
	password := ""
	for _, e := range db.Env {
		if v, ok := strings.CutPrefix(e, "POSTGRES_PASSWORD="); ok {
			password = v
		}
	}
	if len(r.rt.Started) != 1 || db.Name != "yawl-rehearsal-dep_1-acme-db" || db.Image != "pgvector/pgvector:pg17-trixie" || db.Network != "yawl-rehearsal-dep_1" ||
		!slices.Equal(db.Aliases, []string{"acme-db-rehearsal"}) || len(db.Networks) != 0 || len(db.Ports) != 0 || len(db.Mounts) != 0 ||
		db.Memory != 512<<20 || db.CPU != 1 || db.Labels["yawl.rehearsal"] != "1" || len(password) < 20 {
		t.Fatalf("scratch %+v", db)
	}
	restored := false
	for _, run := range r.rt.Ran {
		if strings.Contains(strings.Join(run.Spec.Cmd, " "), "pg_restore") {
			restored = string(run.Stdin) == "0\nPGDMP the dump" && run.Spec.Network == "yawl-rehearsal-dep_1" && run.Spec.Labels["yawl.rehearsal"] == "1"
		}
	}
	if !restored {
		t.Fatalf("restore %+v", r.rt.Ran)
	}
	rel := r.ran("yawl-rehearsal-dep_1-release")
	if len(rel) != 1 {
		t.Fatalf("release ran %d times", len(rel))
	}
	s := rel[0].Spec
	if s.Image != "yawl/acme-production-api:dep_1" || !slices.Equal(s.Cmd, []string{"/app/migrate", "up"}) || s.Network != "yawl-rehearsal-dep_1" || len(s.Networks) != 0 ||
		s.CPU != 0.5 || s.Memory != 256<<20 || s.HostNetwork || len(s.Ports) != 0 || s.Labels["yawl.rehearsal"] != "1" || s.Labels["yawl.project"] != "" {
		t.Fatalf("release %+v", s)
	}
	for _, e := range []string{"DATABASE_URL=postgres://app:" + password + "@acme-db-rehearsal:5432/app?sslmode=disable", "GREETING=hi", "PORT=10000"} {
		if !slices.Contains(s.Env, e) {
			t.Fatalf("release env %v lacks %s", s.Env, e)
		}
	}
	if slices.ContainsFunc(s.Env, func(e string) bool { return strings.Contains(e, "live-secret") }) {
		t.Fatalf("the live database URL reached the rehearsal: %v", s.Env)
	}
	if !slices.Equal(s.Mounts, []runtime.Mount{{Target: "/app/uploads", Volume: true}}) {
		t.Fatalf("mounts %+v", s.Mounts)
	}
	r.cleanedUp(t)
}

func TestRehearseReleaseFailureStopsTheDeploy(t *testing.T) {
	r := rehearseSetup(t)
	r.release = func(runtime.ContainerSpec) (string, int, string, error) {
		return "== 20261205 AddEmailIndex: migrating\n", 1, "ERROR:  could not create unique index \"users_email\"\n", nil
	}
	res, _ := r.run(t)
	if res.OK || !strings.Contains(res.Cause, "exited with code 1 on a copy of acme-db") || !strings.Contains(res.Cause, `could not create unique index "users_email"`) ||
		!strings.HasSuffix(res.Cause, "Production was not touched.") || !strings.Contains(res.Output, "AddEmailIndex") {
		t.Fatalf("%+v", res)
	}
	r.cleanedUp(t)
}

func TestRehearseSaysWhenTheReleaseNeedsTheNetwork(t *testing.T) {
	r := rehearseSetup(t)
	r.release = func(runtime.ContainerSpec) (string, int, string, error) {
		return "", 2, "curl: (6) Could not resolve host: hooks.slack.com\n", nil
	}
	res, _ := r.run(t)
	if res.OK || !strings.HasPrefix(res.Cause, "Rehearsal: the release exited with code 2 on a copy of acme-db: curl: (6) Could not resolve host: hooks.slack.com. It tried to reach the network:") ||
		!strings.Contains(res.Cause, "switch rehearsal off for api") || !strings.HasSuffix(res.Cause, "Production was not touched.") {
		t.Fatalf("%+v", res)
	}
}

func TestRehearseQuotesTheRealErrorBeforeANetworkWarning(t *testing.T) {
	r := rehearseSetup(t)
	r.release = func(runtime.ContainerSpec) (string, int, string, error) {
		return "warn: getaddrinfo EAI_AGAIN otel-collector\n== AddEmailNotNull: migrating\n", 1, "ERROR:  column \"email\" of relation \"users\" contains null values\n", nil
	}
	res, _ := r.run(t)
	if res.OK || !strings.HasPrefix(res.Cause, `Rehearsal: the release exited with code 1 on a copy of acme-db: ERROR:  column "email" of relation "users" contains null values.`) ||
		!strings.Contains(res.Cause, "It tried to reach the network (warn: getaddrinfo EAI_AGAIN otel-collector)") {
		t.Fatalf("%q", res.Cause)
	}
}

func TestRehearseCleansUpWhenItsContextEnds(t *testing.T) {
	r := rehearseSetup(t)
	ctx, cancel := context.WithCancel(context.Background())
	r.release = func(runtime.ContainerSpec) (string, int, string, error) {
		cancel()
		time.Sleep(time.Second)
		return "", 0, "", nil
	}
	res := r.d.Handle(ctx, cmd(t, proto.CmdRehearse, r.args))
	var data proto.RehearseData
	json.Unmarshal(res.Data, &data)
	if !res.OK || !strings.Contains(data.Skipped, "context canceled") {
		t.Fatalf("%+v %+v", res, data)
	}
	r.cleanedUp(t)
}

func TestRehearseReleaseTimeoutFails(t *testing.T) {
	r := rehearseSetup(t)
	r.args.Release.Timeout = 50 * time.Millisecond
	r.release = func(runtime.ContainerSpec) (string, int, string, error) {
		time.Sleep(time.Second)
		return "", 0, "", nil
	}
	res, _ := r.run(t)
	if res.OK || !strings.Contains(res.Cause, "did not finish in 50ms on a copy of acme-db") {
		t.Fatalf("%+v", res)
	}
	r.cleanedUp(t)
}

func TestRehearseSkipsWithoutStoppingTheDeploy(t *testing.T) {
	for name, c := range map[string]struct {
		prepare func(*testing.T, *rehearsal)
		skipped string
	}{
		"key":    {func(_ *testing.T, r *rehearsal) { r.args.Databases[0].DrillKey = "0000000000000000" }, "key: the backup of acme-db was made for another drill key"},
		"memory": {func(t *testing.T, _ *rehearsal) { stubHost(t, roomyDisk, 900<<20) }, "memory: 900 MB available, a rehearsal needs 1024 MB"},
		"disk": {func(t *testing.T, _ *rehearsal) {
			stubHost(t, func() (uint64, uint64) { return 10 * gb, 100 * gb }, 4*gb)
		}, "disk: 10240 MB free, the copies need about 16588 MB"},
		"restore": {func(_ *testing.T, r *rehearsal) {
			r.restore = func() (string, int, string, error) {
				return "", 1, "pg_restore: error: unsupported version (1.16) in file header", nil
			}
		}, "the backup of acme-db did not restore: "},
		"none":      {func(_ *testing.T, r *rehearsal) { r.args.Databases = nil }, "nothing to rehearse"},
		"variables": {func(_ *testing.T, r *rehearsal) { r.args.Release.Vars[1].Box = "sealed elsewhere" }, "Cannot open GREETING"},
	} {
		t.Run(name, func(t *testing.T) {
			r := rehearseSetup(t)
			c.prepare(t, r)
			res, data := r.run(t)
			if !res.OK || !strings.HasPrefix(data.Skipped, c.skipped) {
				t.Fatalf("%+v %+v", res, data)
			}
			if len(r.ran("yawl-rehearsal-dep_1-release")) != 0 {
				t.Fatal("the release ran after a skip")
			}
			if len(r.rt.Internal) > 0 {
				r.cleanedUp(t)
			}
		})
	}
}

func TestRehearsalPollerHoldsNoTransaction(t *testing.T) {
	if !strings.Contains(lockWatchScript, "while") || !strings.Contains(lockWatchScript, "psql") || strings.Index(lockWatchScript, "psql") > strings.Index(lockWatchScript, "done") {
		t.Fatalf("the poller must start one psql per tick: %s", lockWatchScript)
	}
	if strings.Contains(strings.ToUpper(lockSQL), "BEGIN") {
		t.Fatal(lockSQL)
	}
}

func TestSweepRehearsals(t *testing.T) {
	rt := &runtime.Fake{}
	ctx := context.Background()
	rt.Start(ctx, runtime.ContainerSpec{Name: "yawl-rehearsal-dep_9-acme-db", Labels: map[string]string{"yawl.rehearsal": "1", "yawl.rehearsal.deploy": "dep_9"}})
	rt.Start(ctx, runtime.ContainerSpec{Name: "yawl-acme-production-api-dep_8", Labels: map[string]string{"yawl.project": "acme"}})
	d := NewDispatcher(rt, &fakeProxy{}, &fakeBuilder{})
	d.SweepRehearsals(ctx)
	if _, err := rt.Inspect(ctx, "yawl-rehearsal-dep_9-acme-db"); err == nil {
		t.Fatal("leftover scratch database kept")
	}
	if _, err := rt.Inspect(ctx, "yawl-acme-production-api-dep_8"); err != nil {
		t.Fatal("an app container was swept")
	}
	if !slices.ContainsFunc(rt.NetsRemoved, func(l map[string]string) bool { return l["yawl.rehearsal"] == "1" && len(l) == 1 }) {
		t.Fatalf("networks %+v", rt.NetsRemoved)
	}
}
