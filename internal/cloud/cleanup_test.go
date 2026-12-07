package cloud

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

const day = 24 * time.Hour

func neverPaidTrial(t *testing.T) (*frontWorld, *fakeMailer, time.Time) {
	captureLog(t)
	f, m := mailFront(t)
	f.person(t, "c1").post("/new", url.Values{"name": {"acme"}, "terms": {"on"}})
	te := time.Now()
	trialEndsAt(t, f, te)
	return f, m, te
}

func retired(t *testing.T, f *frontWorld, name string) bool {
	var cells, names int
	st := f.st(t)
	st.db.QueryRow(`SELECT COUNT(*) FROM cells WHERE name = ?`, name).Scan(&cells)
	st.db.QueryRow(`SELECT COUNT(*) FROM retired WHERE name = ?`, name).Scan(&names)
	return cells == 0 && names == 1
}

func TestCleanupWarnsThenDeletes(t *testing.T) {
	f, m, te := neverPaidTrial(t)
	ctx := context.Background()
	f.tick(ctx, te.Add(16*day-time.Minute))
	if m.count() != 0 {
		t.Fatalf("warned early: %+v", m.sent)
	}
	f.tick(ctx, te.Add(16*day))
	if m.count() != 1 || m.sent[0].To != "b@acme.uz" || m.sent[0].Subject != "Your Yawl Cloud panel acme will be deleted in 14 days" {
		t.Fatalf("%+v", m.sent)
	}
	for _, want := range []string{"https://panel-acme.198-51-100-20.sslip.io", "settings, backup schedules and deploy history", "Your apps keep running on your servers",
		"yawl export", "https://useyawl.com/docs/export", "https://cloud.test/billing", "$3.99 a month"} {
		if !strings.Contains(m.sent[0].Body, want) {
			t.Fatalf("missing %q in %s", want, m.sent[0].Body)
		}
	}
	f.tick(ctx, te.Add(27*day-time.Minute))
	if m.count() != 1 {
		t.Fatalf("%+v", m.sent)
	}
	f.tick(ctx, te.Add(27*day))
	if m.count() != 2 || m.sent[1].Subject != "Your Yawl Cloud panel acme will be deleted in 3 days" {
		t.Fatalf("%+v", m.sent)
	}
	f.tick(ctx, te.Add(30*day-time.Minute))
	if len(f.cells.deleted) != 0 {
		t.Fatalf("deleted early: %v", f.cells.deleted)
	}
	f.tick(ctx, te.Add(30*day+72*time.Hour))
	if !slices.Equal(f.cells.deleted, []string{"acme"}) || !retired(t, f, "acme") {
		t.Fatalf("%v", f.cells.deleted)
	}
	f.tick(ctx, te.Add(31*day+72*time.Hour))
	if len(f.cells.deleted) != 1 || m.count() != 2 {
		t.Fatalf("%v %+v", f.cells.deleted, m.sent)
	}
}

func TestCleanupNeedsDeliveredWarnings(t *testing.T) {
	f, m, te := neverPaidTrial(t)
	m.down = true
	for _, d := range []time.Duration{16 * day, 27 * day, 30 * day, 33 * day, 60 * day} {
		f.tick(context.Background(), te.Add(d))
	}
	st := f.st(t)
	if len(f.cells.deleted) != 0 || st.mailedAt(1, "delete-14d") != 0 || st.mailedAt(1, "delete-3d") != 0 {
		t.Fatalf("%v", f.cells.deleted)
	}
	m.down = false
	f.tick(context.Background(), te.Add(60*day))
	m.down = true
	for _, d := range []time.Duration{61 * day, 75 * day, 90 * day} {
		f.tick(context.Background(), te.Add(d))
	}
	if m.count() != 1 || len(f.cells.deleted) != 0 || st.mailedAt(1, "delete-3d") != 0 {
		t.Fatalf("%+v %v", m.sent, f.cells.deleted)
	}
}

func TestCleanupLeavesPaidThenLapsed(t *testing.T) {
	f, m, te := neverPaidTrial(t)
	f.st(t).db.Exec(`UPDATE billing SET status = 'cancelled', subscription_id = 'sub_1', paid_until = ?`, te.Add(day).UnixMilli())
	for _, d := range []time.Duration{16 * day, 27 * day, 30 * day, 90 * day} {
		f.tick(context.Background(), te.Add(d))
	}
	if m.count() != 0 || len(f.cells.deleted) != 0 {
		t.Fatalf("%+v %v", m.sent, f.cells.deleted)
	}
}

func TestCleanupLeavesSubscribedAfterWarning(t *testing.T) {
	f, m, te := neverPaidTrial(t)
	f.tick(context.Background(), te.Add(16*day))
	f.tick(context.Background(), te.Add(27*day))
	if m.count() != 2 {
		t.Fatalf("%+v", m.sent)
	}
	f.st(t).db.Exec(`UPDATE billing SET status = 'active', subscription_id = 'sub_1'`)
	f.tick(context.Background(), te.Add(40*day))
	if len(f.cells.deleted) != 0 || retired(t, f, "acme") {
		t.Fatalf("%v", f.cells.deleted)
	}
}

func TestCleanupOffWithoutMail(t *testing.T) {
	captureLog(t)
	f, _ := billingFront(t)
	f.person(t, "c1").post("/new", url.Values{"name": {"acme"}, "terms": {"on"}})
	te := time.Now()
	trialEndsAt(t, f, te)
	for _, d := range []time.Duration{16 * day, 27 * day, 30 * day, 90 * day} {
		f.tick(context.Background(), te.Add(d))
	}
	if len(f.cells.deleted) != 0 || retired(t, f, "acme") {
		t.Fatalf("%v", f.cells.deleted)
	}
}

func TestCleanupFinishesHalfDoneDelete(t *testing.T) {
	f, _, te := neverPaidTrial(t)
	f.tick(context.Background(), te.Add(16*day))
	f.tick(context.Background(), te.Add(27*day))
	st := f.st(t)
	if _, err := st.db.Exec(`CREATE TRIGGER no_retire BEFORE INSERT ON retired BEGIN SELECT RAISE(ABORT, 'retire fails'); END`); err != nil {
		t.Fatal(err)
	}
	buf := captureLog(t)
	f.tick(context.Background(), te.Add(30*day))
	if len(f.cells.deleted) != 1 || retired(t, f, "acme") || !strings.Contains(buf.String(), "job=cleanup") {
		t.Fatalf("%v %s", f.cells.deleted, buf)
	}
	st.db.Exec(`DROP TRIGGER no_retire`)
	f.cells.delErr = &OperatorError{Status: 404, Text: "no such environment"}
	buf.Reset()
	f.tick(context.Background(), te.Add(30*day+5*time.Minute))
	if len(f.cells.deleted) != 2 || !retired(t, f, "acme") || strings.Contains(buf.String(), "a tick job failed") ||
		!strings.Contains(buf.String(), "cloud: deleted a never-paid trial panel") {
		t.Fatalf("%v %s", f.cells.deleted, buf)
	}
}

func TestCleanupGivesALateFirstWarningFourteenDays(t *testing.T) {
	f, m, te := neverPaidTrial(t)
	m.down = true
	f.tick(context.Background(), te.Add(16*day))
	m.down = false
	late := te.Add(60 * day)
	f.tick(context.Background(), late)
	f.tick(context.Background(), late.Add(5*time.Minute))
	if m.count() != 1 {
		t.Fatalf("%+v", m.sent)
	}
	f.tick(context.Background(), late.Add(11*day))
	if m.count() != 2 || m.sent[1].Subject != "Your Yawl Cloud panel acme will be deleted in 3 days" {
		t.Fatalf("%+v", m.sent)
	}
	f.tick(context.Background(), late.Add(14*day-time.Minute))
	if len(f.cells.deleted) != 0 {
		t.Fatalf("%v", f.cells.deleted)
	}
	f.tick(context.Background(), late.Add(14*day))
	if len(f.cells.deleted) != 1 {
		t.Fatalf("%v", f.cells.deleted)
	}
}

func TestCleanupWarnsAgainForANewPanel(t *testing.T) {
	f, m, te := neverPaidTrial(t)
	for _, d := range []time.Duration{16 * day, 27 * day, 30 * day} {
		f.tick(context.Background(), te.Add(d))
	}
	if len(f.cells.deleted) != 1 {
		t.Fatalf("%v", f.cells.deleted)
	}
	f.st(t).db.Exec(`UPDATE retired SET until = 0`)
	if res, b := f.person(t, "c1").post("/new", url.Values{"name": {"again"}, "terms": {"on"}}); res.StatusCode != 303 {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	f.tick(context.Background(), te.Add(31*day))
	if len(f.cells.deleted) != 1 || m.count() != 3 || m.sent[2].Subject != "Your Yawl Cloud panel again will be deleted in 14 days" {
		t.Fatalf("%v %+v", f.cells.deleted, m.sent)
	}
}

func TestCleanupSkipsDeleteWhenBillingReadFails(t *testing.T) {
	f, m, te := neverPaidTrial(t)
	if res, b := f.person(t, "c2").post("/new", url.Values{"name": {"beta"}, "terms": {"on"}}); res.StatusCode != 303 {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	trialEndsAt(t, f, te)
	ctx := context.Background()
	f.tick(ctx, te.Add(16*day))
	f.tick(ctx, te.Add(27*day))
	st := f.st(t)
	st.db.Exec(`DELETE FROM mails WHERE account_id = 1`)
	m.onSend = func(to string) {
		if to == "b@acme.uz" {
			st.db.Exec(`ALTER TABLE billing RENAME TO billing_gone`)
		}
	}
	buf := captureLog(t)
	f.tick(ctx, te.Add(30*day))
	if len(f.cells.deleted) != 0 || !strings.Contains(buf.String(), "job=cleanup") {
		t.Fatalf("%v %s", f.cells.deleted, buf)
	}
	m.onSend = nil
	st.db.Exec(`ALTER TABLE billing_gone RENAME TO billing`)
	f.tick(ctx, te.Add(30*day+5*time.Minute))
	if !slices.Equal(f.cells.deleted, []string{"beta"}) {
		t.Fatalf("%v", f.cells.deleted)
	}
}

func TestCleanupIgnoresWarningsFromAnEarlierTrialEnd(t *testing.T) {
	f, m, te := neverPaidTrial(t)
	ctx := context.Background()
	f.tick(ctx, te.Add(16*day))
	f.tick(ctx, te.Add(27*day))
	ends := te.Add(20 * day)
	trialEndsAt(t, f, ends)
	f.tick(ctx, ends.Add(30*day))
	f.tick(ctx, ends.Add(30*day+5*time.Minute))
	if len(f.cells.deleted) != 0 || m.count() != 3 || m.sent[2].Subject != "Your Yawl Cloud panel acme will be deleted in 14 days" {
		t.Fatalf("%v %+v", f.cells.deleted, m.sent)
	}
	f.tick(ctx, ends.Add(41*day))
	f.tick(ctx, ends.Add(41*day+5*time.Minute))
	if len(f.cells.deleted) != 0 || m.count() != 4 || m.sent[3].Subject != "Your Yawl Cloud panel acme will be deleted in 3 days" {
		t.Fatalf("%v %+v", f.cells.deleted, m.sent)
	}
	f.tick(ctx, ends.Add(44*day))
	if !slices.Equal(f.cells.deleted, []string{"acme"}) {
		t.Fatalf("%v", f.cells.deleted)
	}
}

func TestCleanupCountsTheLastWarningOnlyAfterTheFirst(t *testing.T) {
	f, m, te := neverPaidTrial(t)
	f.st(t).db.Exec(`INSERT INTO mails (account_id, kind, at) VALUES (1, 'delete-14d', ?), (1, 'delete-3d', ?)`, te.Add(-day).UnixMilli(), te.Add(40*day).UnixMilli())
	ctx := context.Background()
	f.tick(ctx, te.Add(41*day))
	f.tick(ctx, te.Add(43*day))
	if len(f.cells.deleted) != 0 || m.count() != 1 || m.sent[0].Subject != "Your Yawl Cloud panel acme will be deleted in 14 days" {
		t.Fatalf("%v %+v", f.cells.deleted, m.sent)
	}
	f.tick(ctx, te.Add(52*day))
	f.tick(ctx, te.Add(55*day))
	if !slices.Equal(f.cells.deleted, []string{"acme"}) || m.count() != 2 || m.sent[1].Subject != "Your Yawl Cloud panel acme will be deleted in 3 days" {
		t.Fatalf("%v %+v", f.cells.deleted, m.sent)
	}
}
