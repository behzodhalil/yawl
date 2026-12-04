package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/behzodhalil/yawl/internal/server/store"
	"github.com/behzodhalil/yawl/internal/server/updateguard"
)

func takeFor(t *testing.T, r *updateguard.Result, floor string) (*App, string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "y.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	data := t.TempDir()
	if r != nil {
		if err := updateguard.WriteResult(data, *r); err != nil {
			t.Fatal(err)
		}
	}
	if floor != "" {
		if err := os.WriteFile(store.FloorFile(data), []byte(`{"floor":"`+floor+`"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return New(st), data
}

func announced(t *testing.T, a *App) (kinds, bodies []string) {
	t.Helper()
	ctx := context.Background()
	rows, err := a.St.DB.QueryContext(ctx, `SELECT e.kind, o.body FROM events e JOIN outbox o ON o.event_id = e.id ORDER BY e.created_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, b string
		if err := rows.Scan(&k, &b); err != nil {
			t.Fatal(err)
		}
		kinds, bodies = append(kinds, k), append(bodies, b)
	}
	return
}

func TestTakeUpdateResult(t *testing.T) {
	cases := []struct {
		name   string
		result updateguard.Result
		floor  string
		kind   string
		text   string
	}{
		{"rolled back", updateguard.Result{From: "0.1.26", To: "0.1.27", Outcome: "rolled_back", Reason: "no answer in 2 minutes"}, "",
			"panel.update.rolled_back", "Update to v0.1.27 did not come up; the panel went back to v0.1.26: no answer in 2 minutes."},
		{"blocked at a floor", updateguard.Result{From: "0.1.26", To: "0.1.27", Outcome: "blocked", Reason: "stopped answering"}, "0.1.27",
			"panel.update.blocked", "Update to v0.1.27 did not come up and cannot go back past v0.1.27: stopped answering."},
		{"blocked without a floor", updateguard.Result{From: "0.1.26", To: "0.1.27", Outcome: "blocked", Reason: "could not put v0.1.26 back: disk full"}, "",
			"panel.update.blocked", "Update to v0.1.27 did not come up and could not go back: could not put v0.1.26 back: disk full."},
		{"stopped check", updateguard.Result{From: "0.1.26", To: "0.1.27", Outcome: "blocked", Reason: updateguard.ReasonCancelled}, "0.1.27",
			"panel.update.blocked", "Update to v0.1.27 was not confirmed: the check stopped before it finished."},
		{"ok", updateguard.Result{From: "0.1.26", To: "0.1.27", Outcome: "ok"}, "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, data := takeFor(t, &c.result, c.floor)
			ctx := context.Background()
			if err := a.TakeUpdateResult(ctx, data); err != nil {
				t.Fatal(err)
			}
			kinds, bodies := announced(t, a)
			if c.kind == "" {
				if len(kinds) != 0 {
					t.Fatalf("ok announced %v", kinds)
				}
			} else if len(kinds) != 1 || kinds[0] != c.kind || !strings.Contains(bodies[0], c.text) {
				t.Fatalf("got %v %q, want %s %q", kinds, bodies, c.kind, c.text)
			}
			if _, err := os.Stat(filepath.Join(data, updateguard.ResultFile)); !os.IsNotExist(err) {
				t.Fatalf("result file still there: %v", err)
			}
			if _, err := updateguard.ReadResult(filepath.Join(data, updateguard.SeenFile)); err != nil {
				t.Fatalf("seen file: %v", err)
			}
			if err := a.TakeUpdateResult(ctx, data); err != nil {
				t.Fatal(err)
			}
			if again, _ := announced(t, a); len(again) != len(kinds) {
				t.Fatalf("second call announced again: %v", again)
			}
		})
	}
}

func TestTakeUpdateResultWithNoFile(t *testing.T) {
	a, data := takeFor(t, nil, "")
	if err := a.TakeUpdateResult(context.Background(), data); err != nil {
		t.Fatal(err)
	}
	if kinds, _ := announced(t, a); len(kinds) != 0 {
		t.Fatalf("announced %v", kinds)
	}
}
