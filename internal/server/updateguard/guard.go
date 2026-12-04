package updateguard

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/behzodhalil/yawl/internal/server/store"
	"github.com/behzodhalil/yawl/internal/update"
)

const (
	pollEvery      = 2 * time.Second
	answerWithin   = 120 * time.Second
	steadyFor      = 30 * time.Second
	finalPollTries = 3
	healthTimeout  = 5 * time.Second
	journalLines   = "50"
	panelUnit      = "yawl-server"
)

const GuardProtocol = 1

var Protocol string

const probeAnswer = "ok"

func ParseProbe(out string) int {
	word, n, _ := strings.Cut(strings.TrimSpace(out), " ")
	protocol, err := strconv.Atoi(n)
	if word != probeAnswer || err != nil || protocol < 0 {
		return 0
	}
	return protocol
}

const (
	OutcomeOK         = "ok"
	OutcomeRolledBack = "rolled_back"
	OutcomeBlocked    = "blocked"
)

const (
	reasonNoAnswer  = "no answer in 2 minutes"
	reasonRestarted = "restarted while being checked"
	reasonStopped   = "stopped answering"
	ReasonCancelled = "check stopped before it finished"
)

type Guard struct {
	Exe, Data, Listen, From, To string
	Health                      func(ctx context.Context) (string, error)
	Unit                        func(ctx context.Context) (pid string, restarts int, err error)
	Restart                     func(ctx context.Context) error
	Journal                     func(ctx context.Context) string
	Now                         func() time.Time
	Sleep                       func(ctx context.Context, d time.Duration) error
}

type unitState struct {
	pid      string
	restarts int
}

func (g *Guard) Run(ctx context.Context) Result {
	r, restart := g.verdict(ctx)
	r.From, r.To, r.At = g.From, g.To, g.Now().Unix()
	if err := WriteResult(g.Data, r); err != nil {
		slog.Error("update-guard: result not written", "err", err)
	}
	if err := os.Remove(filepath.Join(g.Data, LockFile)); err != nil && !os.IsNotExist(err) {
		slog.Error("update-guard: lock not removed", "err", err)
	}
	if !restart {
		return r
	}
	if err := g.Restart(ctx); err != nil {
		r.Reason += "; restart failed: " + err.Error()
		if _, statErr := os.Stat(filepath.Join(g.Data, ResultFile)); statErr != nil {
			slog.Error("update-guard: restart failed after the panel took the result", "err", err)
		} else if err := WriteResult(g.Data, r); err != nil {
			slog.Error("update-guard: result not written", "err", err)
		}
	}
	return r
}

func (g *Guard) verdict(ctx context.Context) (r Result, restart bool) {
	reason, err := g.check(ctx)
	if err != nil || ctx.Err() != nil {
		return Result{Outcome: OutcomeBlocked, Reason: ReasonCancelled}, false
	}
	if reason == "" {
		return Result{Outcome: OutcomeOK}, false
	}
	journal := g.Journal(ctx)
	if why := g.staysForward(); why != "" {
		return Result{Outcome: OutcomeBlocked, Reason: fmt.Sprintf("%s; not going back to v%s: %s", reason, g.From, why), Journal: journal}, false
	}
	if err := update.SwapBack(g.Exe); err != nil {
		return Result{Outcome: OutcomeBlocked, Reason: fmt.Sprintf("could not put v%s back: %v", g.From, err), Journal: journal}, false
	}
	return Result{Outcome: OutcomeRolledBack, Reason: reason, Journal: journal}, true
}

func (g *Guard) staysForward() string {
	var f struct {
		Floor string `json:"floor"`
	}
	err := readJSON(store.FloorFile(g.Data), &f)
	switch {
	case os.IsNotExist(err):
		return ""
	case err != nil:
		return fmt.Sprintf("update-floor.json unreadable: %v", err)
	case update.Older(g.From, f.Floor):
		return fmt.Sprintf("the data needs v%s or newer", f.Floor)
	}
	return ""
}

func (g *Guard) check(ctx context.Context) (string, error) {
	reason, err := g.awaitAnswer(ctx)
	if reason != "" || err != nil {
		return reason, err
	}
	return g.holdSteady(ctx)
}

func (g *Guard) awaitAnswer(ctx context.Context) (string, error) {
	deadline := g.Now().Add(answerWithin)
	for {
		v, err := g.Health(ctx)
		if err == nil && v == g.To {
			return "", nil
		}
		if !g.Now().Before(deadline) {
			if err == nil {
				return wrongVersion(v, g.To), nil
			}
			return reasonNoAnswer, nil
		}
		if err := g.Sleep(ctx, pollEvery); err != nil {
			return "", err
		}
	}
}

func (g *Guard) holdSteady(ctx context.Context) (string, error) {
	until := g.Now().Add(steadyFor)
	var base *unitState
	for {
		if pid, restarts, err := g.Unit(ctx); err == nil {
			now := unitState{pid, restarts}
			if base == nil {
				base = &now
			} else if now != *base {
				return reasonRestarted, nil
			}
		}
		if !g.Now().Before(until) {
			break
		}
		if err := g.Sleep(ctx, pollEvery); err != nil {
			return "", err
		}
	}
	return g.finalAnswer(ctx)
}

func (g *Guard) finalAnswer(ctx context.Context) (string, error) {
	for try := 1; ; try++ {
		v, err := g.Health(ctx)
		if err == nil && v == g.To {
			return "", nil
		}
		if err == nil {
			return wrongVersion(v, g.To), nil
		}
		if try == finalPollTries {
			return reasonStopped, nil
		}
		if err := g.Sleep(ctx, pollEvery); err != nil {
			return "", err
		}
	}
}

func wrongVersion(answered, to string) string {
	return fmt.Sprintf("answered v%s, not v%s", answered, to)
}

func Main(ctx context.Context, args []string) error {
	g := &Guard{Now: time.Now, Sleep: sleep, Unit: systemdUnit, Restart: restartPanel, Journal: panelJournal}
	fs := flag.NewFlagSet("server update-guard", flag.ContinueOnError)
	fs.StringVar(&g.Exe, "exe", "", "panel binary the update replaced")
	fs.StringVar(&g.Data, "data", "", "panel state directory")
	fs.StringVar(&g.Listen, "listen", "", "address the panel serves on")
	fs.StringVar(&g.From, "from", "", "version before the update")
	fs.StringVar(&g.To, "to", "", "version the update installed")
	probe := fs.Bool("probe", false, "print ok and the guard protocol, then exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *probe {
		fmt.Println(probeAnswer, GuardProtocol)
		return nil
	}
	if g.Exe == "" || g.Data == "" || g.Listen == "" || g.From == "" || g.To == "" {
		return errors.New("usage: yawl server update-guard --exe E --data D --listen L --from V --to V")
	}
	g.Health = httpHealth(g.Listen)
	r := g.Run(ctx)
	slog.Info("update-guard", "from", r.From, "to", r.To, "outcome", r.Outcome, "reason", r.Reason)
	return nil
}

func httpHealth(listen string) func(ctx context.Context) (string, error) {
	client := &http.Client{Timeout: healthTimeout}
	return func(ctx context.Context) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+listen+"/api/health", nil)
		if err != nil {
			return "", err
		}
		res, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return "", fmt.Errorf("health: %s", res.Status)
		}
		var body struct {
			Version string `json:"version"`
		}
		if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
			return "", err
		}
		return body.Version, nil
	}
}

func systemdUnit(ctx context.Context) (string, int, error) {
	out, err := exec.CommandContext(ctx, "systemctl", "show", panelUnit, "-p", "MainPID", "-p", "NRestarts").Output()
	if err != nil {
		return "", 0, err
	}
	return parseUnit(string(out))
}

func parseUnit(out string) (string, int, error) {
	var pid, restarts string
	for _, line := range strings.Split(out, "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "MainPID":
			pid = v
		case "NRestarts":
			restarts = v
		}
	}
	n, err := strconv.Atoi(restarts)
	if pid == "" || err != nil {
		return "", 0, fmt.Errorf("systemctl show %s: %q", panelUnit, out)
	}
	return pid, n, nil
}

func restartPanel(ctx context.Context) error {
	if out, err := exec.CommandContext(ctx, "systemctl", "restart", panelUnit).CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func panelJournal(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "journalctl", "-u", panelUnit, "-n", journalLines, "--no-pager").CombinedOutput()
	if err != nil {
		return fmt.Sprintf("%s\njournalctl: %v", out, err)
	}
	return string(out)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
