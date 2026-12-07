package workers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/behzodhalil/yawl/internal/proto"
	"github.com/behzodhalil/yawl/internal/server/app"
	"github.com/behzodhalil/yawl/internal/server/store"
	"github.com/behzodhalil/yawl/internal/server/store/db"
	"github.com/behzodhalil/yawl/internal/server/vault"
)

type rehearsalAgent struct {
	fakeSender
	data    proto.RehearseData
	cause   string
	err     error
	holding chan struct{}
}

func (a *rehearsalAgent) Send(ctx context.Context, id string, c proto.Command) (proto.Result, error) {
	if c.Name != proto.CmdRehearse {
		return a.fakeSender.Send(ctx, id, c)
	}
	a.mu.Lock()
	a.sent = append(a.sent, c)
	a.mu.Unlock()
	if a.holding != nil {
		close(a.holding)
		<-ctx.Done()
		return proto.Result{}, ctx.Err()
	}
	if a.err != nil {
		return proto.Result{}, a.err
	}
	if a.cause != "" {
		return proto.Result{Key: c.Key, Cause: a.cause}, nil
	}
	b, _ := json.Marshal(a.data)
	return proto.Result{Key: c.Key, OK: true, Data: b}, nil
}

type rehearsalWorld struct {
	st  *store.Store
	svc string
	gw  *rehearsalAgent
	v   *vault.Vault
}

func newRehearsalWorld(t *testing.T) *rehearsalWorld {
	t.Helper()
	st, svc := releaseSvc(t, "web", true)
	ctx := context.Background()
	v := mustVault(t, st)
	st.Q.SetSetting(ctx, db.SetSettingParams{Key: "storage.endpoint", Value: "s3.example.com"})
	st.Q.SetSetting(ctx, db.SetSettingParams{Key: "storage.bucket", Value: "acme-backups"})
	vault.SetSecret(ctx, st.Q, v, "storage.access_key", []byte("AK"))
	vault.SetSecret(ctx, st.Q, v, "storage.secret_key", []byte("storage-secret"))
	return &rehearsalWorld{st: st, svc: svc, v: v, gw: &rehearsalAgent{data: proto.RehearseData{RestoreMs: 4700, ReleaseMs: 4400}}}
}

func (w *rehearsalWorld) queue(t *testing.T) string {
	t.Helper()
	id, err := app.New(w.st).Deploy(context.Background(), w.svc, "", "owner")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (w *rehearsalWorld) run(t *testing.T, id, at string) db.Deploy {
	t.Helper()
	r := NewRunner(w.st, w.gw, nil)
	r.V, r.Now = w.v, func() time.Time { return utc(at) }
	if err := r.Run(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	d, _ := w.st.Q.GetDeploy(context.Background(), id)
	return d
}

func (w *rehearsalWorld) deploy(t *testing.T, at string) db.Deploy {
	t.Helper()
	return w.run(t, w.queue(t), at)
}

func (w *rehearsalWorld) step(t *testing.T, id, name string) db.DeployStep {
	t.Helper()
	steps, _ := w.st.Q.DeploySteps(context.Background(), id)
	for _, s := range steps {
		if s.Step == name {
			return s
		}
	}
	return db.DeployStep{}
}

func (w *rehearsalWorld) backup(t *testing.T, id, at, stats string) {
	t.Helper()
	drillableBackup(t, w.st, "svc_db", id, utc(at).UnixMilli())
	if stats != "" {
		exec(t, w.st, `UPDATE backups SET stats_json = ? WHERE id = ?`, stats, id)
	}
}

func (w *rehearsalWorld) rehearsals() []proto.RehearseArgs {
	var out []proto.RehearseArgs
	for _, c := range w.gw.sent {
		if c.Name == proto.CmdRehearse {
			var a proto.RehearseArgs
			json.Unmarshal(c.Args, &a)
			out = append(out, a)
		}
	}
	return out
}

func TestRehearsalBeforeSnapshotWithReport(t *testing.T) {
	w := newRehearsalWorld(t)
	ctx := context.Background()
	w.backup(t, "bak_1", "2026-12-05 03:00", "")
	earlier := w.deploy(t, "2026-12-05 10:00")
	w.gw.sent = nil
	w.gw.data.Locks = []proto.TableLock{{Database: "acme-db", Table: "public.users", Mode: "AccessExclusiveLock", HeldMs: 6200},
		{Database: "acme-db", Table: "public.orders", Mode: "ShareLock", HeldMs: 1100}}
	d := w.deploy(t, "2026-12-05 12:00")
	if d.State != "live" {
		t.Fatalf("%s %s", d.State, d.Cause)
	}
	if got := w.gw.names()[:5]; !slices.Equal(got, []string{proto.CmdBuild, proto.CmdRehearse, proto.CmdSnapshot, proto.CmdRelease, proto.CmdStart}) {
		t.Fatalf("sent %v", w.gw.names())
	}
	a := w.rehearsals()[0]
	var rel proto.ReleaseArgs
	json.Unmarshal(w.gw.sent[3].Args, &rel)
	if b1, b2 := mustJSON(a.Release), mustJSON(rel); b1 != b2 {
		t.Fatalf("rehearsal release %s\nreal release %s", b1, b2)
	}
	want := proto.RehearseDB{Name: "acme-db", Version: 17, Vars: []string{"DATABASE_URL"}, Key: "yawl/acme/bak_1.dump.age", SHA256: "abc123", DrillKey: "ab12cd34", SizeBytes: 9000, RolesSHA256: "def456"}
	if len(a.Databases) != 1 || mustJSON(a.Databases[0]) != mustJSON(want) || a.Storage.Bucket != "acme-backups" || a.Storage.SecretKey != "storage-secret" {
		t.Fatalf("%+v", a)
	}
	out := w.step(t, d.ID, "rehearse").Output
	for _, line := range []string{
		"Rehearsed on a copy of acme-db from its backup of 2026-12-05 03:00 UTC.",
		"Restore 4.7 s, release 4.4 s.",
		"public.users   AccessExclusiveLock (blocks reads and writes)  6.2 s",
		"public.orders  ShareLock (blocks writes)  1.1 s",
		"warning: public.users was locked against reads and writes for 6.2 s; in production every query on it waits that long.",
		"1 release ran in production after this backup (" + earlier.ID + "); the rehearsal ran it again on the copy first.",
	} {
		if !strings.Contains(out, line) {
			t.Fatalf("report lacks %q:\n%s", line, out)
		}
	}
	if n := events(t, w.st, "deploy.warning"); n != 1 {
		t.Fatalf("%d warnings", n)
	}
	rows, _ := w.st.Q.ListOutbox(ctx)
	locks := 0
	for _, r := range rows {
		if strings.Contains(r.Body, "public.users") {
			locks++
		}
	}
	if locks != 1 {
		t.Fatalf("outbox %+v", rows)
	}
	if out := w.step(t, earlier.ID, "rehearse").Output; !strings.Contains(out, "No release ran in production after this backup.") || !strings.Contains(out, "No table was locked against reads or writes.") {
		t.Fatalf("first report:\n%s", out)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestRehearsalSkipsAndTheDeployGoesOn(t *testing.T) {
	for name, c := range map[string]struct {
		prepare func(*testing.T, *rehearsalWorld, string)
		note    string
		sent    bool
	}{
		"no backup": {func(*testing.T, *rehearsalWorld, string) {}, "Skipped: acme-db has no backup this server can restore yet", false},
		"big database": {func(t *testing.T, w *rehearsalWorld, _ string) {
			w.backup(t, "bak_1", "2026-12-05 03:00", `{"size":3221225472,"tables":{}}`)
		}, "Skipped: acme-db's newest backup holds 3.0 GB, over the 2.0 GB limit for a rehearsal on every deploy; deploy with --rehearse (or Deploy with rehearsal) to rehearse anyway.", false},
		"big database, asked": {func(t *testing.T, w *rehearsalWorld, id string) {
			w.backup(t, "bak_1", "2026-12-05 03:00", `{"size":3221225472,"tables":{}}`)
			must(t, w.st.Q.SetDeployRehearse(context.Background(), id))
		}, "Rehearsed on a copy of acme-db", true},
		"object size when no baseline": {func(t *testing.T, w *rehearsalWorld, _ string) {
			w.backup(t, "bak_1", "2026-12-05 03:00", "")
			exec(t, w.st, `UPDATE backups SET stats_json = '', size = ? WHERE id = 'bak_1'`, int64(3)<<30)
		}, "holds 3.0 GB", false},
		"old backup": {func(t *testing.T, w *rehearsalWorld, _ string) {
			w.backup(t, "bak_1", "2026-12-04 09:00", "")
		}, "Skipped: acme-db's newest backup this server can restore started 2026-12-04 09:00 UTC, more than 26 hours ago.", false},
		"old agent": {func(t *testing.T, w *rehearsalWorld, _ string) {
			w.backup(t, "bak_1", "2026-12-05 03:00", "")
			w.gw.cause = "unknown command Rehearse"
		}, "Skipped: the agent on hel1 cannot rehearse yet; it can once it follows the panel's update.", true},
		"agent did not answer": {func(t *testing.T, w *rehearsalWorld, _ string) {
			w.backup(t, "bak_1", "2026-12-05 03:00", "")
			w.gw.err = errors.New("agent not connected")
		}, "Skipped: the agent did not answer: agent not connected", true},
		"drills off": {func(t *testing.T, w *rehearsalWorld, _ string) {
			w.backup(t, "bak_1", "2026-12-05 03:00", "")
			must(t, w.st.Q.SetSetting(context.Background(), db.SetSettingParams{Key: "drill.enabled", Value: "0"}))
		}, "Skipped: restore drills are off for acme-db, and a rehearsal restores what a drill would.", false},
		"drills off for the database": {func(t *testing.T, w *rehearsalWorld, _ string) {
			w.backup(t, "bak_1", "2026-12-05 03:00", "")
			exec(t, w.st, `UPDATE services SET drill = 0 WHERE id = 'svc_db'`)
		}, "Skipped: restore drills are off for acme-db, and a rehearsal restores what a drill would.", false},
		"agent guard": {func(t *testing.T, w *rehearsalWorld, _ string) {
			w.backup(t, "bak_1", "2026-12-05 03:00", "")
			w.gw.data.Skipped = "memory: 700 MB available, a rehearsal needs 1024 MB"
		}, "Skipped: memory: 700 MB available, a rehearsal needs 1024 MB", true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRehearsalWorld(t)
			id := w.queue(t)
			c.prepare(t, w, id)
			d := w.run(t, id, "2026-12-05 12:00")
			if d.State != "live" {
				t.Fatalf("%s %s", d.State, d.Cause)
			}
			s := w.step(t, id, "rehearse")
			if s.State != "ok" || !strings.Contains(s.Output, c.note) {
				t.Fatalf("step %s %q", s.State, s.Output)
			}
			if sent := len(w.rehearsals()) > 0; sent != c.sent {
				t.Fatalf("rehearse sent: %v", sent)
			}
			if !slices.Contains(w.gw.names(), proto.CmdRelease) {
				t.Fatalf("the release did not run: %v", w.gw.names())
			}
		})
	}
}

func TestRehearsalSwitchedOff(t *testing.T) {
	w := newRehearsalWorld(t)
	w.backup(t, "bak_1", "2026-12-05 03:00", "")
	must(t, w.st.Q.SetServiceRehearse(context.Background(), db.SetServiceRehearseParams{Rehearse: 0, ID: w.svc}))
	d := w.deploy(t, "2026-12-05 12:00")
	if s := w.step(t, d.ID, "rehearse"); s.ID != "" || len(w.rehearsals()) != 0 || d.State != "live" {
		t.Fatalf("step %+v sent %v", s, w.gw.names())
	}
}

func TestRehearsalFailureStopsBeforeSnapshot(t *testing.T) {
	w := newRehearsalWorld(t)
	ctx := context.Background()
	first := w.deploy(t, "2026-12-05 10:00")
	w.backup(t, "bak_1", "2026-12-05 03:00", "")
	w.gw.sent = nil
	w.gw.cause = "Rehearsal: the release exited with code 1 on a copy of acme-db: ERROR: column \"email\" contains null values. Production was not touched."
	d := w.deploy(t, "2026-12-05 12:00")
	s, _ := w.st.Q.GetService(ctx, w.svc)
	if d.State != "failed" || d.Cause != w.gw.cause || s.CurrentDeployID.String != first.ID {
		t.Fatalf("deploy %s %q current %s", d.State, d.Cause, s.CurrentDeployID.String)
	}
	if st := w.step(t, d.ID, "rehearse"); st.State != "failed" {
		t.Fatalf("%+v", st)
	}
	for _, n := range []string{proto.CmdSnapshot, proto.CmdRelease, proto.CmdStart} {
		if slices.Contains(w.gw.names(), n) {
			t.Fatalf("sent %v after a failed rehearsal", w.gw.names())
		}
	}
}

func TestRehearsalSkippedWhenResumedPastSnapshot(t *testing.T) {
	w := newRehearsalWorld(t)
	ctx := context.Background()
	w.backup(t, "bak_1", "2026-12-05 03:00", "")
	id := w.queue(t)
	now := utc("2026-12-05 11:00").UnixMilli()
	for _, step := range []string{"build", "snapshot"} {
		must(t, w.st.Q.AddDeployStep(ctx, db.AddDeployStepParams{ID: "stp_" + step, DeployID: id, Step: step, StartedAt: now, CreatedAt: now, UpdatedAt: now}))
		must(t, w.st.Q.FinishDeployStep(ctx, db.FinishDeployStepParams{State: "ok", FinishedAt: sql.NullInt64{Int64: now, Valid: true}, UpdatedAt: now, DeployID: id, Step: step}))
	}
	exec(t, w.st, `UPDATE deploys SET image = 'yawl/acme-production-api:'||id WHERE id = ?`, id)
	d := w.run(t, id, "2026-12-05 12:00")
	if s := w.step(t, id, "rehearse"); d.State != "live" || len(w.rehearsals()) != 0 || !strings.Contains(s.Output, "Skipped: this deploy had passed its snapshot before rehearsals") {
		t.Fatalf("%s %+v %v", d.State, s, w.gw.names())
	}
}

func TestRehearsalReportSaysNothingOfLocksItDidNotMeasure(t *testing.T) {
	from := []rehearsedBackup{{"acme-db", utc("2026-12-05 03:00")}}
	out := rehearsalReport(from, proto.RehearseData{RestoreMs: 1000, ReleaseMs: 2000, Unmeasured: "acme-db: the lock poller did not answer in 30s"}, nil)
	if strings.Contains(out, "No table was locked") || !strings.Contains(out, "Locks not measured: acme-db: the lock poller did not answer in 30s.") {
		t.Fatalf("%s", out)
	}
	if out := rehearsalReport(from, proto.RehearseData{}, nil); !strings.Contains(out, "No table was locked against reads or writes.") {
		t.Fatalf("%s", out)
	}
}

func TestRehearsalCanBeCanceled(t *testing.T) {
	w := newRehearsalWorld(t)
	ctx := context.Background()
	first := w.deploy(t, "2026-12-05 10:00")
	w.backup(t, "bak_1", "2026-12-05 03:00", "")
	w.gw.sent = nil
	w.gw.holding = make(chan struct{})
	id := w.queue(t)
	done := make(chan db.Deploy)
	go func() { done <- w.run(t, id, "2026-12-05 12:00") }()
	<-w.gw.holding
	if n, err := w.st.Q.RequestCancel(ctx, db.RequestCancelParams{UpdatedAt: 1, ID: id}); err != nil || n != 1 {
		t.Fatalf("a rehearsing deploy refused the cancel: %d %v", n, err)
	}
	d := <-done
	s, _ := w.st.Q.GetService(ctx, w.svc)
	if d.State != "superseded" || d.Cause != "Canceled." || w.step(t, id, "rehearse").State != "canceled" || s.CurrentDeployID.String != first.ID {
		t.Fatalf("deploy %s %q step %+v", d.State, d.Cause, w.step(t, id, "rehearse"))
	}
	for _, n := range []string{proto.CmdSnapshot, proto.CmdRelease, proto.CmdStart} {
		if slices.Contains(w.gw.names(), n) {
			t.Fatalf("sent %v after a cancel", w.gw.names())
		}
	}
}

func TestRehearsalCarriesTheBackupRoles(t *testing.T) {
	w := newRehearsalWorld(t)
	w.backup(t, "bak_1", "2026-12-05 03:00", "")
	sum := strings.Repeat("ab", 32)
	exec(t, w.st, `UPDATE backups SET roles_sha256 = ? WHERE id = 'bak_1'`, sum)
	if d := w.deploy(t, "2026-12-05 12:00"); d.State != "live" {
		t.Fatalf("%s %s", d.State, d.Cause)
	}
	if a := w.rehearsals(); len(a) != 1 || a[0].Databases[0].RolesSHA256 != sum {
		t.Fatalf("%+v", a)
	}
}
