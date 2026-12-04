package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"
	"time"

	"github.com/behzodhalil/yawl/internal/update"
)

func releaseServer(t *testing.T, version string, good bool) (*httptest.Server, ed25519.PublicKey, *int) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	bin := []byte("agent " + version)
	sum := sha256.Sum256(bin)
	name := "yawl-" + goruntime.GOOS + "-" + goruntime.GOARCH
	sums := []byte(fmt.Sprintf("# yawl %s\n%s  %s\n", version, hex.EncodeToString(sum[:]), name))
	sig := ed25519.Sign(priv, sums)
	if !good {
		sig[0] ^= 1
	}
	fetches := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v" + version + "/SHA256SUMS":
			fetches++
			w.Write(sums)
		case "/v" + version + "/SHA256SUMS.sig":
			w.Write(sig)
		case "/v" + version + "/" + name:
			w.Write(bin)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, pub, &fetches
}

func follower(t *testing.T, base string, key ed25519.PublicKey, current string) (*Follow, string, *int) {
	exe := filepath.Join(t.TempDir(), "yawl")
	os.WriteFile(exe, []byte("agent "+current), 0o755)
	exits := 0
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	return &Follow{Updater: func() (update.Updater, error) { return update.Updater{Base: base, Key: key}, nil },
		Current: current, Exe: exe, Exit: func() { exits++ }, Every: time.Hour, Now: func() time.Time { return now }}, exe, &exits
}

func TestAgentFollowsOnce(t *testing.T) {
	ctx := context.Background()
	srv, key, _ := releaseServer(t, "1.2.0", true)
	f, exe, exits := follower(t, srv.URL, key, "1.1.0")
	f.Check(ctx, "1.2.0")
	if b, _ := os.ReadFile(exe); string(b) != "agent 1.2.0" || *exits != 1 {
		t.Fatalf("%q exits %d", b, *exits)
	}

	bad, key2, fetches := releaseServer(t, "1.3.0", false)
	f, exe, exits = follower(t, bad.URL, key2, "1.1.0")
	f.Check(ctx, "1.3.0")
	f.Check(ctx, "1.3.0")
	if b, _ := os.ReadFile(exe); string(b) != "agent 1.1.0" || *exits != 0 || *fetches != 1 {
		t.Fatalf("%q exits %d fetches %d", b, *exits, *fetches)
	}

	for _, c := range [][2]string{{"dev", "1.1.0"}, {"1.2.0", "dev"}, {"1.1.0", "1.1.0"}, {"", "1.1.0"}} {
		f, _, exits := follower(t, srv.URL, key, c[1])
		f.Check(ctx, c[0])
		if *exits != 0 {
			t.Fatalf("server %q agent %q exited", c[0], c[1])
		}
	}
}

func TestFollowRemembersAcrossRestarts(t *testing.T) {
	ctx := context.Background()
	bad, key, fetches := releaseServer(t, "1.3.0", false)
	state := filepath.Join(t.TempDir(), "update-attempt")
	f, _, _ := follower(t, bad.URL, key, "1.1.0")
	f.StatePath = state
	f.Check(ctx, "1.3.0")
	again, _, _ := follower(t, bad.URL, key, "1.1.0")
	again.StatePath = state
	again.Check(ctx, "1.3.0")
	if *fetches != 1 {
		t.Fatalf("fetched %d times across a restart", *fetches)
	}
}

func TestFollowWaitsForCommands(t *testing.T) {
	ctx := context.Background()
	srv, key, _ := releaseServer(t, "1.2.0", true)
	f, _, exits := follower(t, srv.URL, key, "1.1.0")
	release := make(chan struct{})
	var left time.Duration
	f.Wait = func(c context.Context) error {
		d, _ := c.Deadline()
		left = time.Until(d)
		<-release
		if *exits != 0 {
			t.Error("exited before the commands finished")
		}
		return nil
	}
	go func() { time.Sleep(50 * time.Millisecond); close(release) }()
	f.Check(ctx, "1.2.0")
	if *exits != 1 || left > 30*time.Second || left < 29*time.Second {
		t.Fatalf("exits %d, waited up to %s", *exits, left)
	}
}

func sharedFollower(t *testing.T, disk string, diskErr error) (*Follow, *int, *int) {
	f, _, exits := follower(t, "http://unused.invalid", nil, "1.1.0")
	updaterCalls := 0
	f.Updater = func() (update.Updater, error) {
		updaterCalls++
		return update.Updater{}, fmt.Errorf("must not be called")
	}
	f.SharesExe = func() bool { return true }
	f.DiskVersion = func() (string, error) { return disk, diskErr }
	return f, exits, &updaterCalls
}

func TestSharedExeExitsWhenDiskHasPanelVersion(t *testing.T) {
	f, exits, updaterCalls := sharedFollower(t, "1.2.0", nil)
	waited := 0
	f.Wait = func(context.Context) error { waited++; return nil }
	f.Check(context.Background(), "1.2.0")
	if *exits != 1 || *updaterCalls != 0 || waited != 1 {
		t.Fatalf("exits %d updater %d waited %d", *exits, *updaterCalls, waited)
	}
}

func TestSharedExeWaitsWhenDiskDiffers(t *testing.T) {
	for _, c := range []struct {
		disk string
		err  error
	}{{"1.1.0", nil}, {"", fmt.Errorf("boom")}} {
		f, exits, updaterCalls := sharedFollower(t, c.disk, c.err)
		f.Check(context.Background(), "1.2.0")
		if *exits != 0 || *updaterCalls != 0 {
			t.Fatalf("disk %q: exits %d updater %d", c.disk, *exits, *updaterCalls)
		}
	}
}

func TestSharedExeRechecksEveryMinute(t *testing.T) {
	f, exits, _ := sharedFollower(t, "1.1.0", nil)
	clock := f.Now()
	f.Now = func() time.Time { return clock }
	calls := 0
	disk := "1.1.0"
	f.DiskVersion = func() (string, error) { calls++; return disk, nil }
	f.Check(context.Background(), "1.2.0")
	clock = clock.Add(30 * time.Second)
	f.Check(context.Background(), "1.2.0")
	if calls != 1 || *exits != 0 {
		t.Fatalf("calls %d exits %d", calls, *exits)
	}
	disk = "1.2.0"
	clock = clock.Add(31 * time.Second)
	f.Check(context.Background(), "1.2.0")
	if calls != 2 || *exits != 1 {
		t.Fatalf("calls %d exits %d", calls, *exits)
	}
}

func TestNotSharedStaysGatedByEvery(t *testing.T) {
	srv, key, fetches := releaseServer(t, "1.3.0", false)
	f, _, _ := follower(t, srv.URL, key, "1.1.0")
	clock := f.Now()
	f.Now = func() time.Time { return clock }
	f.SharesExe = func() bool { return false }
	f.Check(context.Background(), "1.3.0")
	clock = clock.Add(2 * time.Minute)
	f.Check(context.Background(), "1.3.0")
	if *fetches != 1 {
		t.Fatalf("fetches %d", *fetches)
	}
}

func TestSharesExeWith(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "yawl")
	os.WriteFile(exe, nil, 0o755)
	link := filepath.Join(dir, "link")
	os.Symlink(exe, link)
	other := filepath.Join(dir, "other")
	os.WriteFile(other, nil, 0o755)
	unit := func(execStart string) string {
		p := filepath.Join(dir, "unit")
		os.WriteFile(p, []byte("[Service]\nExecStart="+execStart+"\n"), 0o644)
		return p
	}
	if !sharesExeWith(unit(link+" server --listen :8080"), exe) {
		t.Fatal("symlinked unit exe not shared")
	}
	if !sharesExeWith(unit("-"+exe+" server"), exe) || !sharesExeWith(unit("\""+exe+"\" server"), exe) {
		t.Fatal("prefixed or quoted unit exe not shared")
	}
	noExec := filepath.Join(dir, "noexec")
	os.WriteFile(noExec, []byte("[Service]\nRestart=always\n"), 0o644)
	if sharesExeWith(noExec, exe) {
		t.Fatal("unit without ExecStart shared")
	}
	if sharesExeWith(unit(other+" server"), exe) {
		t.Fatal("other exe shared")
	}
	if sharesExeWith(filepath.Join(dir, "missing.service"), exe) {
		t.Fatal("missing unit shared")
	}
	os.WriteFile(exe+".prev", nil, 0o755)
	if !sharesExeWith(filepath.Join(dir, "missing.service"), link) {
		t.Fatal("exe with a .prev beside it not shared")
	}
}
