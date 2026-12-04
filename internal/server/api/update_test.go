package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/behzodhalil/yawl/internal/server/updateguard"
	"github.com/behzodhalil/yawl/internal/server/workers"
	"github.com/behzodhalil/yawl/internal/update"
)

func updateServer(t *testing.T, version string, good bool) (*httptest.Server, ed25519.PublicKey) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	bin := []byte("server " + version)
	sum := sha256.Sum256(bin)
	name := "yawl-" + goruntime.GOOS + "-" + goruntime.GOARCH
	sums := []byte(fmt.Sprintf("# yawl %s\n%s  %s\n", version, hex.EncodeToString(sum[:]), name))
	sig := ed25519.Sign(priv, sums)
	if !good {
		sig[0] ^= 1
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v" + version + "/SHA256SUMS":
			w.Write(sums)
		case "/v" + version + "/SHA256SUMS.sig":
			w.Write(sig)
		case "/v" + version + "/" + name:
			w.Write(bin)
		case "/latest":
			w.Write([]byte(`{"tag_name":"v` + version + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, pub
}

func updateAPI(t *testing.T, version string, rel *httptest.Server, key ed25519.PublicKey) (*httptest.Server, string, string, *int) {
	_, _, a := setupApp(t)
	exe := filepath.Join(t.TempDir(), "yawl")
	os.WriteFile(exe, []byte("server "+version), 0o755)
	restarts := 0
	srv := httptest.NewServer(New(Deps{App: a, Version: version, Exe: exe, Data: filepath.Dir(exe), Restart: func() { restarts++ },
		Updater: func() (update.Updater, error) {
			return update.Updater{Base: rel.URL, Latest: rel.URL + "/latest", Key: key}, nil
		}}))
	t.Cleanup(srv.Close)
	tok, _ := a.CreateToken(context.Background(), "x")
	return srv, tok, exe, &restarts
}

func TestUpdateRefusesDev(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	srv, tok, _, _ := updateAPI(t, "dev", rel, key)
	if res, b := call(t, srv, tok, "POST", "/api/update", `{"version":"1.2.0"}`); res.StatusCode != 409 ||
		strings.TrimSpace(string(b)) != "This is a development build; it does not update itself." {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
}

func TestUpdateSwapsAndExits(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	srv, tok, exe, restarts := updateAPI(t, "1.1.0", rel, key)
	if _, b := call(t, srv, tok, "GET", "/api/update", ""); !strings.Contains(string(b), `"current":"1.1.0"`) || !strings.Contains(string(b), `"latest":"1.2.0"`) {
		t.Fatalf("%s", b)
	}
	if res, b := call(t, srv, tok, "POST", "/api/update", `{"version":"1.2.0"}`); res.StatusCode != 202 {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if b, _ := os.ReadFile(exe); string(b) != "server 1.2.0" || *restarts != 1 {
		t.Fatalf("%q restarts %d", b, *restarts)
	}

	bad, key2 := updateServer(t, "1.3.0", false)
	srv, tok, exe, restarts = updateAPI(t, "1.1.0", bad, key2)
	if res, b := call(t, srv, tok, "POST", "/api/update", `{"version":"1.3.0"}`); res.StatusCode != 502 ||
		!strings.Contains(string(b), "The release signature does not match this build's key.") {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if b, _ := os.ReadFile(exe); string(b) != "server 1.1.0" || *restarts != 0 {
		t.Fatalf("%q restarts %d", b, *restarts)
	}
}

func TestUpdateBacksUpFirst(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	for _, c := range []struct {
		backup error
		body   string
		code   int
		swaps  bool
		says   string
	}{
		{nil, `{"version":"1.2.0"}`, 202, true, `"backup":"taken"`},
		{errors.New("upload to acme-backups: 403"), `{"version":"1.2.0"}`, 409, false, "The backup before the update failed: upload to acme-backups: 403"},
		{errors.New("upload to acme-backups: 403"), `{"version":"1.2.0","skip_backup":true}`, 202, true, `"backup":"skipped"`},
		{workers.ErrNoStorage, `{"version":"1.2.0"}`, 202, true, `"backup":"none: backup storage is not set`},
	} {
		_, _, a := setupApp(t)
		exe := filepath.Join(t.TempDir(), "yawl")
		os.WriteFile(exe, []byte("server 1.1.0"), 0o755)
		ran := 0
		srv := httptest.NewServer(New(Deps{App: a, Version: "1.1.0", Exe: exe, Data: filepath.Dir(exe), Restart: func() {},
			RunSelfBackup: func(context.Context) error { ran++; return c.backup },
			Updater: func() (update.Updater, error) {
				return update.Updater{Base: rel.URL, Latest: rel.URL + "/latest", Key: key}, nil
			}}))
		tok, _ := a.CreateToken(context.Background(), "x")
		res, b := call(t, srv, tok, "POST", "/api/update", c.body)
		got, _ := os.ReadFile(exe)
		if res.StatusCode != c.code || (string(got) == "server 1.2.0") != c.swaps || !strings.Contains(string(b), c.says) {
			t.Errorf("%s with %v: %d %s, binary %q", c.body, c.backup, res.StatusCode, b, got)
		}
		if strings.Contains(c.body, "skip_backup") && ran != 0 {
			t.Errorf("skip_backup still backed up")
		}
		srv.Close()
	}
}

func TestUpdateLatestNeverGoesBack(t *testing.T) {
	rel, key := updateServer(t, "1.0.0", true)
	srv, tok, exe, restarts := updateAPI(t, "1.2.0", rel, key)
	if res, b := call(t, srv, tok, "POST", "/api/update", ""); res.StatusCode != 409 ||
		strings.TrimSpace(string(b)) != "The latest release (v1.0.0) is older than this panel (v1.2.0); name the version to go back." {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if b, _ := os.ReadFile(exe); string(b) != "server 1.2.0" || *restarts != 0 {
		t.Fatalf("%q restarts %d", b, *restarts)
	}
	if res, b := call(t, srv, tok, "POST", "/api/update", `{"version":"1.0.0"}`); res.StatusCode != 202 {
		t.Fatalf("named: %d %s", res.StatusCode, b)
	}
}

func TestUpdateKeepsPrev(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	srv, tok, exe, _ := updateAPI(t, "1.1.0", rel, key)
	if res, b := call(t, srv, tok, "POST", "/api/update", `{"version":"1.2.0"}`); res.StatusCode != 202 {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if b, _ := os.ReadFile(exe + ".prev"); string(b) != "server 1.1.0" {
		t.Fatalf("%q", b)
	}
	p, err := updateguard.ReadPrev(filepath.Dir(exe))
	if err != nil || p.Version != "1.1.0" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestHealthWithoutSession(t *testing.T) {
	rel, key := updateServer(t, "0.1.26", true)
	srv, _, _, _ := updateAPI(t, "0.1.26", rel, key)
	res, b := call(t, srv, "", "GET", "/api/health", "")
	if res.StatusCode != 200 || strings.TrimSpace(string(b)) != `{"version":"0.1.26"}` {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
}

func TestUpdateRefusesWhenPrevRecordCannotBeWritten(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	_, _, a := setupApp(t)
	exe := filepath.Join(t.TempDir(), "yawl")
	os.WriteFile(exe, []byte("server 1.1.0"), 0o755)
	restarts := 0
	srv := httptest.NewServer(New(Deps{App: a, Version: "1.1.0", Exe: exe, Data: filepath.Join(t.TempDir(), "missing"), Restart: func() { restarts++ },
		Updater: func() (update.Updater, error) {
			return update.Updater{Base: rel.URL, Latest: rel.URL + "/latest", Key: key}, nil
		}}))
	t.Cleanup(srv.Close)
	tok, _ := a.CreateToken(context.Background(), "x")
	if res, b := call(t, srv, tok, "POST", "/api/update", `{"version":"1.2.0"}`); res.StatusCode != 500 {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if b, _ := os.ReadFile(exe); string(b) != "server 1.1.0" || restarts != 0 {
		t.Fatalf("%q restarts %d", b, restarts)
	}
	if _, err := os.Stat(exe + ".prev"); !os.IsNotExist(err) {
		t.Fatalf("prev: %v", err)
	}
}

type guarded struct {
	srv       *httptest.Server
	tok, exe  string
	data      string
	starts    [][]string
	startErr  error
	restarts  int
	floor     string
	available bool
	backup    error
	during    func()
	probe     int
	target    int
	probed    []string
}

func guardedAPI(t *testing.T, version string, rel *httptest.Server, key ed25519.PublicKey, managed bool) *guarded {
	t.Helper()
	_, _, a := setupApp(t)
	g := &guarded{exe: filepath.Join(t.TempDir(), "yawl"), data: t.TempDir(), available: true, probe: updateguard.GuardProtocol, target: updateguard.GuardProtocol}
	os.WriteFile(g.exe, []byte("server "+version), 0o755)
	g.srv = httptest.NewServer(New(Deps{App: a, Version: version, Exe: g.exe, Data: g.data, Listen: "127.0.0.1:7000", Managed: managed,
		Restart: func() { g.restarts++ },
		RunSelfBackup: func(context.Context) error {
			if g.during != nil {
				g.during()
			}
			return g.backup
		},
		GuardAvailable: func() bool { return g.available },
		ProbeGuard: func(bin string) int {
			g.probed = append(g.probed, bin)
			if bin == g.exe {
				return g.target
			}
			return g.probe
		},
		StartGuard: func(args []string) error {
			g.starts = append(g.starts, args)
			return g.startErr
		},
		Floor: func(context.Context, string) (string, error) { return g.floor, nil },
		Updater: func() (update.Updater, error) {
			return update.Updater{Base: rel.URL, Latest: rel.URL + "/latest", Key: key}, nil
		}}))
	t.Cleanup(g.srv.Close)
	g.tok, _ = a.CreateToken(context.Background(), "x")
	return g
}

func (g *guarded) lock(t *testing.T, at time.Time) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(g.data, updateguard.LockFile), []byte(strconv.FormatInt(at.UnixMilli(), 10)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (g *guarded) locked(t *testing.T) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(g.data, updateguard.LockFile))
	if os.IsNotExist(err) {
		return false
	}
	ms, perr := strconv.ParseInt(string(b), 10, 64)
	if err != nil || perr != nil || time.Since(time.UnixMilli(ms)) > time.Minute {
		t.Fatalf("lock %q %v %v", b, err, perr)
	}
	return true
}

func (g *guarded) withPrev(t *testing.T, version string) {
	t.Helper()
	os.WriteFile(g.exe+".prev", []byte("server "+version), 0o755)
	if err := updateguard.WritePrev(g.data, updateguard.Prev{Version: version}); err != nil {
		t.Fatal(err)
	}
}

func contents(t *testing.T, path string) string {
	t.Helper()
	b, _ := os.ReadFile(path)
	return string(b)
}

func TestUpdateStartsGuard(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.1.0", rel, key, false)
	res, b := call(t, g.srv, g.tok, "POST", "/api/update", `{"version":"1.2.0"}`)
	if res.StatusCode != 202 || !strings.Contains(string(b), `"guard":true`) || !strings.Contains(string(b), `"version":"1.2.0"`) {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	want := []string{g.exe + ".prev", "server", "update-guard",
		"--exe", g.exe, "--data", g.data, "--listen", "127.0.0.1:7000", "--from", "1.1.0", "--to", "1.2.0"}
	if len(g.starts) != 1 || !slices.Equal(g.starts[0], want) {
		t.Fatalf("started %q", g.starts)
	}
	if !g.locked(t) || g.restarts != 1 || !slices.Equal(g.probed, []string{g.exe + ".prev"}) {
		t.Fatalf("lock missing, restarts %d or probed %q", g.restarts, g.probed)
	}
}

func TestDowngradeGuardedOnlyWhenTargetHasHealth(t *testing.T) {
	rel, key := updateServer(t, "1.1.0", true)
	for name, tc := range map[string]struct {
		target int
		guard  string
	}{
		"pre-feature": {0, `"guard":false`},
		"guarded":     {updateguard.GuardProtocol, `"guard":true`},
	} {
		t.Run(name, func(t *testing.T) {
			g := guardedAPI(t, "1.2.0", rel, key, false)
			g.target = tc.target
			res, b := call(t, g.srv, g.tok, "POST", "/api/update", `{"version":"1.1.0"}`)
			if res.StatusCode != 202 || !strings.Contains(string(b), tc.guard) {
				t.Fatalf("%d %s", res.StatusCode, b)
			}
			if !slices.Equal(g.probed, []string{g.exe + ".prev", g.exe}) || g.locked(t) != (tc.target > 0) ||
				len(g.starts) != tc.target || contents(t, g.exe) != "server 1.1.0" {
				t.Fatalf("probed %q starts %d exe %q", g.probed, len(g.starts), contents(t, g.exe))
			}
		})
	}
}

func TestGuardNeedsProtocol(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.1.0", rel, key, false)
	g.probe = updateguard.GuardProtocol - 1
	res, b := call(t, g.srv, g.tok, "POST", "/api/update", `{"version":"1.2.0"}`)
	if res.StatusCode != 202 || !strings.Contains(string(b), `"guard":false`) || len(g.starts) != 0 {
		t.Fatalf("%d %s starts %d", res.StatusCode, b, len(g.starts))
	}
}

func TestGuardGetsAbsoluteData(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.1.0", rel, key, false)
	g.srv.Close()
	dir := t.TempDir()
	t.Chdir(dir)
	os.Mkdir("data", 0o700)
	_, _, a := setupApp(t)
	g.srv = httptest.NewServer(New(Deps{App: a, Version: "1.1.0", Exe: g.exe, Data: "data", Listen: "127.0.0.1:7000",
		GuardAvailable: func() bool { return true },
		ProbeGuard:     func(string) int { return updateguard.GuardProtocol },
		StartGuard:     func(args []string) error { g.starts = append(g.starts, args); return nil },
		Floor:          func(context.Context, string) (string, error) { return "", nil },
		Updater: func() (update.Updater, error) {
			return update.Updater{Base: rel.URL, Latest: rel.URL + "/latest", Key: key}, nil
		}}))
	t.Cleanup(g.srv.Close)
	tok, _ := a.CreateToken(context.Background(), "x")
	if res, b := call(t, g.srv, tok, "POST", "/api/update", `{"version":"1.2.0"}`); res.StatusCode != 202 {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	want, _ := filepath.Abs("data")
	if len(g.starts) != 1 || !slices.Contains(g.starts[0], want) || slices.Contains(g.starts[0], "data") {
		t.Fatalf("started %q, want --data %s", g.starts, want)
	}
}

func TestUpdateRefusedWhileChecking(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.1.0", rel, key, false)
	g.withPrev(t, "1.0.0")
	g.lock(t, time.Now().Add(-9*time.Minute))
	for _, path := range []string{"/api/update", "/api/update/rollback"} {
		if res, b := call(t, g.srv, g.tok, "POST", path, `{"version":"1.2.0"}`); res.StatusCode != 409 ||
			strings.TrimSpace(string(b)) != "an update is still being checked" {
			t.Fatalf("%s: %d %s", path, res.StatusCode, b)
		}
	}
	if contents(t, g.exe) != "server 1.1.0" || len(g.starts) != 0 || g.restarts != 0 {
		t.Fatalf("exe %q starts %d restarts %d", contents(t, g.exe), len(g.starts), g.restarts)
	}
}

func TestStaleLockIgnored(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	for name, content := range map[string]string{
		"old":     strconv.FormatInt(time.Now().Add(-11*time.Minute).UnixMilli(), 10),
		"garbage": "not a time",
	} {
		t.Run(name, func(t *testing.T) {
			g := guardedAPI(t, "1.1.0", rel, key, false)
			os.WriteFile(filepath.Join(g.data, updateguard.LockFile), []byte(content), 0o600)
			if res, b := call(t, g.srv, g.tok, "POST", "/api/update", `{"version":"1.2.0"}`); res.StatusCode != 202 {
				t.Fatalf("%d %s", res.StatusCode, b)
			}
			if !g.locked(t) {
				t.Fatal("fresh lock not written")
			}
		})
	}
}

func TestUpdateWithoutSystemdRun(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.1.0", rel, key, false)
	g.available = false
	res, b := call(t, g.srv, g.tok, "POST", "/api/update", `{"version":"1.2.0"}`)
	if res.StatusCode != 202 || !strings.Contains(string(b), `"guard":false`) {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if g.locked(t) || len(g.starts) != 0 || contents(t, g.exe) != "server 1.2.0" || g.restarts != 1 {
		t.Fatalf("starts %d exe %q restarts %d", len(g.starts), contents(t, g.exe), g.restarts)
	}
}

func TestUpdateGoesOnWhenGuardWillNotStart(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.1.0", rel, key, false)
	g.startErr = errors.New("systemd StartTransientUnit yawl-update-guard.service: unit exists")
	res, b := call(t, g.srv, g.tok, "POST", "/api/update", `{"version":"1.2.0"}`)
	if res.StatusCode != 202 || !strings.Contains(string(b), `"guard":false`) {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if g.locked(t) || len(g.starts) != 1 || contents(t, g.exe) != "server 1.2.0" || g.restarts != 1 {
		t.Fatalf("starts %d exe %q restarts %d", len(g.starts), contents(t, g.exe), g.restarts)
	}
}

func TestRollbackSwapsRoles(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.2.0", rel, key, false)
	g.withPrev(t, "1.1.0")
	res, b := call(t, g.srv, g.tok, "POST", "/api/update/rollback", `{}`)
	if res.StatusCode != 202 || !strings.Contains(string(b), `"version":"1.1.0"`) || !strings.Contains(string(b), `"guard":true`) {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if contents(t, g.exe) != "server 1.1.0" || contents(t, g.exe+".prev") != "server 1.2.0" || g.restarts != 1 {
		t.Fatalf("exe %q prev %q restarts %d", contents(t, g.exe), contents(t, g.exe+".prev"), g.restarts)
	}
	if _, err := os.Stat(g.exe + ".next"); !os.IsNotExist(err) {
		t.Fatalf("next left: %v", err)
	}
	if p, err := updateguard.ReadPrev(g.data); err != nil || p.Version != "1.2.0" {
		t.Fatalf("%+v %v", p, err)
	}
	want := []string{g.exe + ".prev", "server", "update-guard",
		"--exe", g.exe, "--data", g.data, "--listen", "127.0.0.1:7000", "--from", "1.2.0", "--to", "1.1.0"}
	if len(g.starts) != 1 || !slices.Equal(g.starts[0], want) || !g.locked(t) {
		t.Fatalf("started %q", g.starts)
	}
}

func TestRollbackBacksUpFirst(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.2.0", rel, key, false)
	g.withPrev(t, "1.1.0")
	g.backup = errors.New("upload to acme-backups: 403")
	if res, b := call(t, g.srv, g.tok, "POST", "/api/update/rollback", `{}`); res.StatusCode != 409 ||
		!strings.Contains(string(b), "The backup before the update failed: upload to acme-backups: 403") {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if contents(t, g.exe) != "server 1.2.0" || g.restarts != 0 || g.locked(t) {
		t.Fatalf("exe %q restarts %d", contents(t, g.exe), g.restarts)
	}
	if res, b := call(t, g.srv, g.tok, "POST", "/api/update/rollback", `{"skip_backup":true}`); res.StatusCode != 202 {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
}

func TestRollbackRefusedWithoutPrev(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	for name, c := range map[string]struct {
		version        string
		managed        bool
		binary, record bool
		says           string
	}{
		"no binary": {"1.2.0", false, false, true, "There is no earlier version to go back to."},
		"no record": {"1.2.0", false, true, false, "There is no earlier version to go back to."},
		"managed":   {"1.2.0", true, true, true, "The cloud updates this panel."},
		"dev build": {"dev", false, true, true, "This is a development build; it does not update itself."},
	} {
		t.Run(name, func(t *testing.T) {
			g := guardedAPI(t, c.version, rel, key, c.managed)
			g.withPrev(t, "1.1.0")
			if !c.binary {
				os.Remove(g.exe + ".prev")
			}
			if !c.record {
				os.Remove(filepath.Join(g.data, updateguard.PrevFile))
			}
			if res, b := call(t, g.srv, g.tok, "POST", "/api/update/rollback", `{}`); res.StatusCode != 409 || strings.TrimSpace(string(b)) != c.says {
				t.Fatalf("%d %s", res.StatusCode, b)
			}
			if contents(t, g.exe) != "server "+c.version || g.restarts != 0 || len(g.starts) != 0 {
				t.Fatalf("exe %q restarts %d", contents(t, g.exe), g.restarts)
			}
		})
	}
}

func TestRollbackBlockedByFloor(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.2.0", rel, key, false)
	g.withPrev(t, "1.1.0")
	g.floor = "1.2.0"
	blocked := "A change in v1.2.0 cannot be undone by going back past v1.2.0."
	if res, b := call(t, g.srv, g.tok, "POST", "/api/update/rollback", `{}`); res.StatusCode != 409 || strings.TrimSpace(string(b)) != blocked {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if contents(t, g.exe) != "server 1.2.0" || contents(t, g.exe+".prev") != "server 1.1.0" || g.restarts != 0 {
		t.Fatalf("exe %q restarts %d", contents(t, g.exe), g.restarts)
	}
	if _, b := call(t, g.srv, g.tok, "GET", "/api/update", ""); !strings.Contains(string(b), `"prev_blocked":"`+blocked+`"`) {
		t.Fatalf("%s", b)
	}
	g.floor = "1.1.0"
	if res, b := call(t, g.srv, g.tok, "POST", "/api/update/rollback", `{}`); res.StatusCode != 202 {
		t.Fatalf("onto its own floor: %d %s", res.StatusCode, b)
	}
}

func TestRollbackAdminOnly(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.2.0", rel, key, false)
	g.withPrev(t, "1.1.0")
	dev := memberToken(t, g.srv, g.tok, "dev@acme.uz", "developer")
	for _, c := range [][2]string{{"POST", "/api/update/rollback"}, {"DELETE", "/api/update/result"}} {
		if res, b := call(t, g.srv, dev, c[0], c[1], `{}`); res.StatusCode != 403 {
			t.Fatalf("%s %s: %d %s", c[0], c[1], res.StatusCode, b)
		}
	}
	if contents(t, g.exe) != "server 1.2.0" {
		t.Fatalf("exe %q", contents(t, g.exe))
	}
}

func TestUpdateStateShowsPrevGuardAndResult(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.2.0", rel, key, false)
	_, b := call(t, g.srv, g.tok, "GET", "/api/update", "")
	if !strings.Contains(string(b), `"guard":true`) || strings.Contains(string(b), `"prev"`) || strings.Contains(string(b), `"result"`) {
		t.Fatalf("%s", b)
	}
	g.withPrev(t, "1.1.0")
	seen := updateguard.Result{From: "1.1.0", To: "1.2.0", Outcome: "ok", At: 1700000000}
	b, _ = json.Marshal(seen)
	os.WriteFile(filepath.Join(g.data, updateguard.SeenFile), b, 0o600)
	g.available = false
	_, b = call(t, g.srv, g.tok, "GET", "/api/update", "")
	var out struct {
		Prev        string
		PrevBlocked *string `json:"prev_blocked"`
		Guard       *bool
		Result      *updateguard.Result
	}
	if err := json.Unmarshal(b, &out); err != nil || out.Prev != "1.1.0" || out.PrevBlocked != nil || out.Guard == nil || *out.Guard ||
		out.Result == nil || *out.Result != seen {
		t.Fatalf("%s %v", b, err)
	}
	if res, b := call(t, g.srv, g.tok, "DELETE", "/api/update/result", ""); res.StatusCode != 204 && res.StatusCode != 200 {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if _, err := os.Stat(filepath.Join(g.data, updateguard.SeenFile)); !os.IsNotExist(err) {
		t.Fatalf("seen file left: %v", err)
	}
	if _, b := call(t, g.srv, g.tok, "GET", "/api/update", ""); strings.Contains(string(b), `"result"`) {
		t.Fatalf("%s", b)
	}
}

func TestUpdateStateSaysWhileChecking(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.2.0", rel, key, false)
	if _, b := call(t, g.srv, g.tok, "GET", "/api/update", ""); !strings.Contains(string(b), `"checking":false`) {
		t.Fatalf("%s", b)
	}
	g.lock(t, time.Now())
	if _, b := call(t, g.srv, g.tok, "GET", "/api/update", ""); !strings.Contains(string(b), `"checking":true`) {
		t.Fatalf("%s", b)
	}
}

func TestUpdateStateCheckingUntilResultTaken(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.2.0", rel, key, false)
	if err := updateguard.WriteResult(g.data, updateguard.Result{From: "1.1.0", To: "1.2.0", Outcome: updateguard.OutcomeOK}); err != nil {
		t.Fatal(err)
	}
	if _, b := call(t, g.srv, g.tok, "GET", "/api/update", ""); !strings.Contains(string(b), `"checking":true`) {
		t.Fatalf("unseen result: %s", b)
	}
	if err := os.Rename(filepath.Join(g.data, updateguard.ResultFile), filepath.Join(g.data, updateguard.SeenFile)); err != nil {
		t.Fatal(err)
	}
	if _, b := call(t, g.srv, g.tok, "GET", "/api/update", ""); !strings.Contains(string(b), `"checking":false`) {
		t.Fatalf("result taken: %s", b)
	}
}

func TestOneSwapAtATime(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.1.0", rel, key, false)
	g.withPrev(t, "1.0.0")
	g.during = func() {
		g.during = nil
		for _, path := range []string{"/api/update", "/api/update/rollback"} {
			if res, b := call(t, g.srv, g.tok, "POST", path, `{"version":"1.2.0"}`); res.StatusCode != 409 ||
				strings.TrimSpace(string(b)) != "an update is still being checked" {
				t.Errorf("%s while swapping: %d %s", path, res.StatusCode, b)
			}
		}
	}
	if res, b := call(t, g.srv, g.tok, "POST", "/api/update", `{"version":"1.2.0"}`); res.StatusCode != 202 {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if contents(t, g.exe) != "server 1.2.0" || contents(t, g.exe+".prev") != "server 1.1.0" || len(g.starts) != 1 {
		t.Fatalf("exe %q prev %q starts %d", contents(t, g.exe), contents(t, g.exe+".prev"), len(g.starts))
	}
}

func TestUpdateWithoutGuardInOldBinary(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.1.0", rel, key, false)
	g.probe = 0
	res, b := call(t, g.srv, g.tok, "POST", "/api/update", `{"version":"1.2.0"}`)
	if res.StatusCode != 202 || !strings.Contains(string(b), `"guard":false`) {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if !slices.Equal(g.probed, []string{g.exe + ".prev"}) || g.locked(t) || len(g.starts) != 0 || contents(t, g.exe) != "server 1.2.0" {
		t.Fatalf("probed %q starts %d exe %q", g.probed, len(g.starts), contents(t, g.exe))
	}
}

func TestRollbackWithoutGuardInLeftBinary(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.2.0", rel, key, false)
	g.withPrev(t, "1.1.0")
	g.probe = 0
	res, b := call(t, g.srv, g.tok, "POST", "/api/update/rollback", `{}`)
	if res.StatusCode != 202 || !strings.Contains(string(b), `"guard":false`) {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if !slices.Equal(g.probed, []string{g.exe + ".prev"}) || g.locked(t) || len(g.starts) != 0 || contents(t, g.exe) != "server 1.1.0" {
		t.Fatalf("probed %q starts %d exe %q", g.probed, len(g.starts), contents(t, g.exe))
	}
}

func TestNoSecondSwapBeforeRestart(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.1.0", rel, key, false)
	g.available = false
	if res, b := call(t, g.srv, g.tok, "POST", "/api/update", `{"version":"1.2.0"}`); res.StatusCode != 202 {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	for _, path := range []string{"/api/update", "/api/update/rollback"} {
		if res, b := call(t, g.srv, g.tok, "POST", path, `{"version":"1.2.0"}`); res.StatusCode != 409 ||
			strings.TrimSpace(string(b)) != "the panel is restarting" {
			t.Fatalf("%s after a swap: %d %s", path, res.StatusCode, b)
		}
	}
	if contents(t, g.exe+".prev") != "server 1.1.0" || g.restarts != 1 {
		t.Fatalf("prev %q restarts %d", contents(t, g.exe+".prev"), g.restarts)
	}
}

func TestUpdateResultCarriesNoJournal(t *testing.T) {
	rel, key := updateServer(t, "1.2.0", true)
	g := guardedAPI(t, "1.2.0", rel, key, false)
	os.WriteFile(filepath.Join(g.data, updateguard.SeenFile), []byte(`{"from":"1.1.0","to":"1.2.0","outcome":"rolled_back","reason":"stopped answering","journal":"panic: db password wrong","at":1700000000}`), 0o600)
	viewer := memberToken(t, g.srv, g.tok, "view@acme.uz", "viewer")
	want := updateguard.Result{From: "1.1.0", To: "1.2.0", Outcome: "rolled_back", Reason: "stopped answering", At: 1700000000}
	for _, tok := range []string{g.tok, viewer} {
		res, b := call(t, g.srv, tok, "GET", "/api/update", "")
		var out struct{ Result updateguard.Result }
		json.Unmarshal(b, &out)
		if res.StatusCode != 200 || out.Result != want || strings.Contains(string(b), "journal") || strings.Contains(string(b), "panic") {
			t.Fatalf("%d %s", res.StatusCode, b)
		}
	}
}
