package updateguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	fromVersion = "0.1.26"
	toVersion   = "0.1.27"
	failedRun   = "panic: first line"
)

var errNoAnswer = errors.New("connection refused")

type host struct {
	start    time.Time
	now      time.Time
	restarts int
	exe      string
}

func (h *host) elapsed() time.Duration { return h.now.Sub(h.start) }

func steadyUnit(time.Duration) (string, int) { return "100", 0 }

func answersTo(time.Duration) (string, error) { return toVersion, nil }

func newGuard(t *testing.T, health func(time.Duration) (string, error), unit func(time.Duration) (string, int)) (*Guard, *host) {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	os.MkdirAll(data, 0o700)
	h := &host{start: time.Unix(1700000000, 0), exe: filepath.Join(dir, "yawl")}
	h.now = h.start
	os.WriteFile(h.exe, []byte("new"), 0o755)
	os.WriteFile(h.exe+".prev", []byte("old"), 0o755)
	os.WriteFile(filepath.Join(data, LockFile), []byte("1"), 0o600)
	return &Guard{
		Exe: h.exe, Data: data, Listen: "127.0.0.1:7000", From: fromVersion, To: toVersion,
		Health: func(context.Context) (string, error) { return health(h.elapsed()) },
		Unit: func(context.Context) (string, int, error) {
			pid, n := unit(h.elapsed())
			return pid, n, nil
		},
		Restart: func(context.Context) error { h.restarts++; return nil },
		Journal: func(context.Context) string { return failedRun },
		Now:     func() time.Time { return h.now },
		Sleep: func(ctx context.Context, d time.Duration) error {
			h.now = h.now.Add(d)
			return ctx.Err()
		},
	}, h
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func finished(t *testing.T, g *Guard, h *host, r Result, outcome string, after time.Duration) {
	t.Helper()
	if r.Outcome != outcome || r.From != fromVersion || r.To != toVersion || r.At != h.start.Add(after).Unix() {
		t.Fatalf("%+v, want %s at +%s", r, outcome, after)
	}
	stored, err := ReadResult(filepath.Join(g.Data, ResultFile))
	if err != nil || stored != r {
		t.Fatalf("stored %+v %v, returned %+v", stored, err, r)
	}
	if _, err := os.Stat(filepath.Join(g.Data, LockFile)); !os.IsNotExist(err) {
		t.Fatalf("lock left: %v", err)
	}
}

func kept(t *testing.T, h *host) {
	t.Helper()
	if read(t, h.exe) != "new" || read(t, h.exe+".prev") != "old" || h.restarts != 0 {
		t.Fatalf("exe %q prev %q restarts %d", read(t, h.exe), read(t, h.exe+".prev"), h.restarts)
	}
	if _, err := os.Stat(h.exe + ".failed"); !os.IsNotExist(err) {
		t.Fatalf("failed made: %v", err)
	}
}

func rolledBack(t *testing.T, g *Guard, h *host, r Result, reason string, after time.Duration) {
	t.Helper()
	finished(t, g, h, r, "rolled_back", after)
	if r.Reason != reason || r.Journal != failedRun {
		t.Fatalf("reason %q journal %q, want %q", r.Reason, r.Journal, reason)
	}
	if read(t, h.exe) != "old" || read(t, h.exe+".failed") != "new" || h.restarts != 1 {
		t.Fatalf("exe %q failed %q restarts %d", read(t, h.exe), read(t, h.exe+".failed"), h.restarts)
	}
}

func TestGuardHealthy(t *testing.T) {
	g, h := newGuard(t, func(e time.Duration) (string, error) {
		if e < 2*pollEvery {
			return "", errNoAnswer
		}
		return toVersion, nil
	}, steadyUnit)
	r := g.Run(context.Background())
	finished(t, g, h, r, "ok", 2*pollEvery+steadyFor)
	if r.Reason != "" || r.Journal != "" {
		t.Fatalf("%+v", r)
	}
	kept(t, h)
}

func TestGuardNoAnswer(t *testing.T) {
	g, h := newGuard(t, func(time.Duration) (string, error) { return "", errNoAnswer }, steadyUnit)
	rolledBack(t, g, h, g.Run(context.Background()), "no answer in 2 minutes", answerWithin)
}

func TestGuardOldPanelThenSilenceIsNoAnswer(t *testing.T) {
	g, h := newGuard(t, func(e time.Duration) (string, error) {
		if e < 10*time.Second {
			return fromVersion, nil
		}
		return "", errNoAnswer
	}, steadyUnit)
	rolledBack(t, g, h, g.Run(context.Background()), "no answer in 2 minutes", answerWithin)
}

func TestGuardWrongVersion(t *testing.T) {
	g, h := newGuard(t, func(time.Duration) (string, error) { return fromVersion, nil }, steadyUnit)
	rolledBack(t, g, h, g.Run(context.Background()), "answered v0.1.26, not v0.1.27", answerWithin)
}

func TestGuardRestartsInWindow(t *testing.T) {
	for name, unit := range map[string]func(time.Duration) (string, int){
		"NRestarts": func(e time.Duration) (string, int) {
			if e < 10*time.Second {
				return "100", 0
			}
			return "100", 1
		},
		"MainPID": func(e time.Duration) (string, int) {
			if e < 10*time.Second {
				return "100", 0
			}
			return "200", 0
		},
	} {
		t.Run(name, func(t *testing.T) {
			g, h := newGuard(t, answersTo, unit)
			rolledBack(t, g, h, g.Run(context.Background()), "restarted while being checked", 10*time.Second)
		})
	}
}

func TestGuardStopsAnswering(t *testing.T) {
	g, h := newGuard(t, func(e time.Duration) (string, error) {
		if e >= steadyFor {
			return "", errNoAnswer
		}
		return toVersion, nil
	}, steadyUnit)
	rolledBack(t, g, h, g.Run(context.Background()), "stopped answering", steadyFor+(finalPollTries-1)*pollEvery)
}

func TestGuardRetriesOneSlowFinalAnswer(t *testing.T) {
	g, h := newGuard(t, func(e time.Duration) (string, error) {
		if e >= steadyFor && e < steadyFor+(finalPollTries-1)*pollEvery {
			return "", context.DeadlineExceeded
		}
		return toVersion, nil
	}, steadyUnit)
	finished(t, g, h, g.Run(context.Background()), "ok", steadyFor+(finalPollTries-1)*pollEvery)
	kept(t, h)
}

func TestGuardWrongVersionOnFinalPollIsNotRetried(t *testing.T) {
	g, h := newGuard(t, func(e time.Duration) (string, error) {
		if e >= steadyFor {
			return fromVersion, nil
		}
		return toVersion, nil
	}, steadyUnit)
	rolledBack(t, g, h, g.Run(context.Background()), "answered v0.1.26, not v0.1.27", steadyFor)
}

func TestGuardStoppedDuringFinalPollLeavesBinaries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	g, h := newGuard(t, func(e time.Duration) (string, error) {
		if e >= steadyFor {
			cancel()
			return "", context.Canceled
		}
		return toVersion, nil
	}, steadyUnit)
	g.Sleep = func(ctx context.Context, d time.Duration) error {
		h.now = h.now.Add(d)
		return nil
	}
	r := g.Run(ctx)
	if r.Outcome != "blocked" || r.Reason != "check stopped before it finished" {
		t.Fatalf("%+v", r)
	}
	kept(t, h)
}

func TestGuardToleratesSlowPoll(t *testing.T) {
	g, h := newGuard(t, func(e time.Duration) (string, error) {
		if e == 10*time.Second {
			return "", context.DeadlineExceeded
		}
		return toVersion, nil
	}, steadyUnit)
	finished(t, g, h, g.Run(context.Background()), "ok", steadyFor)
	kept(t, h)
}

func TestGuardToleratesUnreadableUnit(t *testing.T) {
	g, h := newGuard(t, answersTo, steadyUnit)
	g.Unit = func(context.Context) (string, int, error) {
		if h.elapsed() == 4*time.Second {
			return "", 0, errors.New("dbus timeout")
		}
		return "100", 0, nil
	}
	finished(t, g, h, g.Run(context.Background()), "ok", steadyFor)
	kept(t, h)
}

func TestGuardBlockedByFloor(t *testing.T) {
	g, h := newGuard(t, func(time.Duration) (string, error) { return "", errNoAnswer }, steadyUnit)
	os.WriteFile(filepath.Join(g.Data, "update-floor.json"), []byte(`{"floor":"0.1.30"}`), 0o644)
	r := g.Run(context.Background())
	finished(t, g, h, r, "blocked", answerWithin)
	if !strings.Contains(r.Reason, "0.1.30") || !strings.Contains(r.Reason, "no answer in 2 minutes") || r.Journal != failedRun {
		t.Fatalf("%+v", r)
	}
	kept(t, h)
}

func TestGuardRollsBackOntoItsOwnFloor(t *testing.T) {
	g, h := newGuard(t, func(time.Duration) (string, error) { return "", errNoAnswer }, steadyUnit)
	os.WriteFile(filepath.Join(g.Data, "update-floor.json"), []byte(`{"floor":"0.1.26"}`), 0o644)
	rolledBack(t, g, h, g.Run(context.Background()), "no answer in 2 minutes", answerWithin)
}

func TestGuardBlockedByUnreadableFloor(t *testing.T) {
	g, h := newGuard(t, func(time.Duration) (string, error) { return "", errNoAnswer }, steadyUnit)
	os.WriteFile(filepath.Join(g.Data, "update-floor.json"), []byte(`{"floor":`), 0o644)
	r := g.Run(context.Background())
	finished(t, g, h, r, "blocked", answerWithin)
	if !strings.Contains(r.Reason, "update-floor.json") {
		t.Fatalf("%+v", r)
	}
	kept(t, h)
}

func TestGuardSwapBackFails(t *testing.T) {
	g, h := newGuard(t, func(time.Duration) (string, error) { return "", errNoAnswer }, steadyUnit)
	os.Remove(h.exe + ".prev")
	r := g.Run(context.Background())
	finished(t, g, h, r, "blocked", answerWithin)
	if !strings.HasPrefix(r.Reason, "could not put v0.1.26 back: ") || r.Journal != failedRun {
		t.Fatalf("%+v", r)
	}
	if read(t, h.exe) != "new" || h.restarts != 0 {
		t.Fatalf("exe %q restarts %d", read(t, h.exe), h.restarts)
	}
}

func TestGuardRestartFails(t *testing.T) {
	g, h := newGuard(t, func(time.Duration) (string, error) { return "", errNoAnswer }, steadyUnit)
	g.Restart = func(context.Context) error { h.restarts++; return errors.New("unit masked") }
	rolledBack(t, g, h, g.Run(context.Background()), "no answer in 2 minutes; restart failed: unit masked", answerWithin)
}

func TestGuardRestartsAfterResultWritten(t *testing.T) {
	g, h := newGuard(t, func(time.Duration) (string, error) { return "", errNoAnswer }, steadyUnit)
	g.Restart = func(context.Context) error {
		h.restarts++
		if r, err := ReadResult(filepath.Join(g.Data, ResultFile)); err != nil || r.Outcome != "rolled_back" {
			t.Errorf("result at restart: %+v %v", r, err)
		}
		if _, err := os.Stat(filepath.Join(g.Data, LockFile)); !os.IsNotExist(err) {
			t.Errorf("lock held at restart: %v", err)
		}
		return nil
	}
	rolledBack(t, g, h, g.Run(context.Background()), "no answer in 2 minutes", answerWithin)
}

func TestGuardRestartFailsAfterResultTaken(t *testing.T) {
	g, h := newGuard(t, func(time.Duration) (string, error) { return "", errNoAnswer }, steadyUnit)
	g.Restart = func(context.Context) error {
		h.restarts++
		os.Rename(filepath.Join(g.Data, ResultFile), filepath.Join(g.Data, SeenFile))
		return errors.New("unit masked")
	}
	r := g.Run(context.Background())
	if r.Reason != "no answer in 2 minutes; restart failed: unit masked" {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(filepath.Join(g.Data, ResultFile)); !os.IsNotExist(err) {
		t.Fatalf("result written again after it was taken: %v", err)
	}
}

func TestGuardStoppedLeavesBinaries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	g, h := newGuard(t, func(e time.Duration) (string, error) {
		if e >= 6*time.Second {
			cancel()
		}
		return "", errNoAnswer
	}, steadyUnit)
	r := g.Run(ctx)
	finished(t, g, h, r, "blocked", 6*time.Second+pollEvery)
	if r.Reason != "check stopped before it finished" {
		t.Fatalf("%+v", r)
	}
	kept(t, h)
}

func TestHTTPHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"version":"0.1.27"}`)
	}))
	defer srv.Close()
	v, err := httpHealth(strings.TrimPrefix(srv.URL, "http://"))(context.Background())
	if err != nil || v != "0.1.27" {
		t.Fatalf("%q %v", v, err)
	}
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "starting", 503) })
	if _, err := httpHealth(strings.TrimPrefix(srv.URL, "http://"))(context.Background()); err == nil {
		t.Fatal("want an error on 503")
	}
}

func TestParseUnit(t *testing.T) {
	pid, n, err := parseUnit("NRestarts=3\nMainPID=4242\n")
	if err != nil || pid != "4242" || n != 3 {
		t.Fatalf("%q %d %v", pid, n, err)
	}
	if _, _, err := parseUnit("MainPID=4242\n"); err == nil {
		t.Fatal("want an error without NRestarts")
	}
}

func TestMainRefusesMissingFlags(t *testing.T) {
	if err := Main(context.Background(), []string{"--exe", "/usr/local/bin/yawl", "--data", t.TempDir()}); err == nil {
		t.Fatal("want a usage error")
	}
}

func TestMainProbe(t *testing.T) {
	r, w, _ := os.Pipe()
	stdout := os.Stdout
	os.Stdout = w
	err := Main(context.Background(), []string{"--probe"})
	os.Stdout = stdout
	w.Close()
	out, _ := io.ReadAll(r)
	if err != nil || string(out) != "ok 1\n" || ParseProbe(string(out)) != GuardProtocol {
		t.Fatalf("%q %v", out, err)
	}
}

func TestParseProbe(t *testing.T) {
	for out, want := range map[string]int{"ok 1\n": 1, "ok 2": 2, "ok\n": 0, "": 0, "ok x": 0, "unknown server command": 0, "ok -1": 0} {
		if got := ParseProbe(out); got != want {
			t.Errorf("%q: %d, want %d", out, got, want)
		}
	}
}
