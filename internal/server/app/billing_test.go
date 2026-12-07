package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/behzodhalil/yawl/internal/server/store"
)

type fakeFront struct {
	answer atomic.Value
	calls  atomic.Int32
}

func newFakeFront(t *testing.T, answer string) (*fakeFront, *httptest.Server) {
	f := &fakeFront{}
	f.answer.Store(answer)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer cell-tok" {
			http.Error(w, "unauthorized", 401)
			return
		}
		a := f.answer.Load().(string)
		if a == "" {
			http.Error(w, "down", 500)
			return
		}
		w.Write([]byte(a))
	}))
	t.Cleanup(s.Close)
	return f, s
}

const (
	unpaid   = `{"state":"ended","deploys":false,"card_url":"https://cloud.test/billing"}`
	trialing = `{"state":"trialing","trial_ends":1800000000000,"deploys":true,"card_url":"https://cloud.test/billing"}`
)

func TestBillingRefusesNewDeploys(t *testing.T) {
	st, svc := seed(t)
	_, front := newFakeFront(t, unpaid)
	a := New(st)
	a.Billing = &Billing{URL: front.URL, Token: "cell-tok"}
	_, err := a.Deploy(context.Background(), svc, "", "owner")
	if !errors.Is(err, ErrUnpaid) || err.Error() != "New deploys are paused until this panel's subscription is paid; running apps keep running." {
		t.Fatalf("%v", err)
	}
	if _, err := a.DeployNoCache(context.Background(), svc, "", "owner"); !errors.Is(err, ErrUnpaid) {
		t.Fatalf("no cache: %v", err)
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM deploys`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d deploys queued", n)
	}
}

func TestBillingSkipsPushes(t *testing.T) {
	a, _ := pushSeed(t)
	_, front := newFakeFront(t, unpaid)
	a.Billing = &Billing{URL: front.URL, Token: "cell-tok"}
	ids, err := a.Push(context.Background(), "d-1", "acme/api", "main", "c0ffee", "behzod")
	if err != nil || len(ids) != 0 {
		t.Fatalf("%v %v", ids, err)
	}
	var n int
	a.St.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'push.skipped' AND json_extract(body_json, '$.reason') = ?`, ErrUnpaid.Error()).Scan(&n)
	if n != 2 {
		t.Fatalf("%d skipped", n)
	}
}

func TestBillingAsksTheFront(t *testing.T) {
	st, svc := seed(t)
	f, front := newFakeFront(t, trialing)
	now := time.Unix(1_800_000_000, 0)
	a := New(st)
	a.Now = func() time.Time { return now }
	a.Billing = &Billing{URL: front.URL, Token: "cell-tok"}
	ctx := context.Background()
	if _, err := a.Deploy(ctx, svc, "", "owner"); err != nil {
		t.Fatal(err)
	}
	if s, _ := a.BillingState(ctx); s.State != "trialing" || s.TrialEndsMs != 1_800_000_000_000 || s.CardURL != "https://cloud.test/billing" {
		t.Fatalf("%+v", s)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("%d calls: the answer is kept", f.calls.Load())
	}
	f.answer.Store(unpaid)
	now = now.Add(31 * time.Second)
	if _, err := a.Deploy(ctx, svc, "", "owner"); !errors.Is(err, ErrUnpaid) {
		t.Fatalf("after 30 s the front is asked again: %v", err)
	}
	f.answer.Store("")
	now = now.Add(31 * time.Second)
	if _, err := a.Deploy(ctx, svc, "", "owner"); !errors.Is(err, ErrUnpaid) {
		t.Fatalf("down, last answer: %v", err)
	}

	fresh := New(st)
	fresh.Billing = &Billing{URL: front.URL, Token: "cell-tok"}
	if _, err := fresh.Deploy(ctx, svc, "", "owner"); err != nil {
		t.Fatalf("never answered: %v", err)
	}
	self := New(st)
	calls := f.calls.Load()
	if _, err := self.Deploy(ctx, svc, "", "owner"); err != nil || f.calls.Load() != calls {
		t.Fatalf("self-hosted: %v %d", err, f.calls.Load()-calls)
	}
	if _, err := self.BillingState(ctx); !errors.Is(err, ErrNoBilling) {
		t.Fatalf("%v", err)
	}
}

const active = `{"state":"active","deploys":true}`

func serverCap(t *testing.T, answer string) int {
	st, _ := seed(t)
	_, front := newFakeFront(t, answer)
	a := New(st)
	a.Limits = Limits{Servers: 3}
	a.Billing = &Billing{URL: front.URL, Token: "cell-tok"}
	return a.ServerCap(context.Background())
}

func TestServerCapActiveIsUncapped(t *testing.T) {
	if n := serverCap(t, active); n != 0 {
		t.Fatal(n)
	}
}

func TestServerCapTrialKeepsLimit(t *testing.T) {
	if n := serverCap(t, trialing); n != 3 {
		t.Fatal(n)
	}
}

func TestServerCapFrontDownKeepsLimit(t *testing.T) {
	if n := serverCap(t, ""); n != 3 {
		t.Fatal(n)
	}
}

func reportedUsage(t *testing.T, st *store.Store) url.Values {
	t.Helper()
	var got atomic.Value
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.URL.Query())
		w.Write([]byte(trialing))
	}))
	t.Cleanup(front.Close)
	a := New(st)
	a.Billing = &Billing{URL: front.URL, Token: "cell-tok"}
	if _, err := a.BillingState(context.Background()); err != nil {
		t.Fatal(err)
	}
	return got.Load().(url.Values)
}

func queueDeploy(t *testing.T, st *store.Store, svc, state string, current bool) {
	t.Helper()
	id, err := New(st).Deploy(context.Background(), svc, "", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`UPDATE deploys SET state = ? WHERE id = ?`, state, id); err != nil {
		t.Fatal(err)
	}
	if current {
		if _, err := st.DB.Exec(`UPDATE services SET current_deploy_id = ? WHERE id = ?`, id, svc); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBillingReportsUsage(t *testing.T) {
	st, svc := seed(t)
	queueDeploy(t, st, svc, "live", true)
	q := reportedUsage(t, st)
	if q.Get("servers") != "1" || q.Get("deploys") != "1" {
		t.Fatalf("%v", q)
	}
}

func TestBillingUsageSkipsCancelledDeploys(t *testing.T) {
	st, svc := seed(t)
	queueDeploy(t, st, svc, "superseded", false)
	q := reportedUsage(t, st)
	if q.Get("servers") != "1" || q.Get("deploys") != "0" {
		t.Fatalf("%v", q)
	}
}

func TestBillingUsageOmitsFailedCount(t *testing.T) {
	st, _ := seed(t)
	if _, err := st.DB.Exec(`DROP TABLE deploys`); err != nil {
		t.Fatal(err)
	}
	q := reportedUsage(t, st)
	if _, ok := q["deploys"]; ok || q.Get("servers") != "1" {
		t.Fatalf("%v", q)
	}
}

func TestBillingCancelledCallerDoesNotPoisonCache(t *testing.T) {
	st, _ := seed(t)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		w.Write([]byte(unpaid))
	}))
	t.Cleanup(front.Close)
	a := New(st)
	a.Billing = &Billing{URL: front.URL, Token: "cell-tok"}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if s, err := a.BillingState(gone); err != nil || s.Deploys {
		t.Fatalf("%+v %v", s, err)
	}
	if err := a.unpaid(context.Background()); !errors.Is(err, ErrUnpaid) {
		t.Fatal(err)
	}
}

func TestBillingFailureIsCachedBriefly(t *testing.T) {
	st, _ := seed(t)
	f, front := newFakeFront(t, "")
	now := time.Unix(1_800_000_000, 0)
	a := New(st)
	a.Now = func() time.Time { return now }
	a.Billing = &Billing{URL: front.URL, Token: "cell-tok"}
	ctx := context.Background()
	if _, err := a.BillingState(ctx); err == nil {
		t.Fatal("no error")
	}
	now = now.Add(10 * time.Second)
	if _, err := a.BillingState(ctx); err == nil || f.calls.Load() != 1 {
		t.Fatalf("%v %d calls", err, f.calls.Load())
	}
	now = now.Add(21 * time.Second)
	a.BillingState(ctx)
	if f.calls.Load() != 2 {
		t.Fatalf("%d calls", f.calls.Load())
	}
}

func TestBillingWarmCellBacksOffWhileFrontDown(t *testing.T) {
	st, _ := seed(t)
	f, front := newFakeFront(t, trialing)
	start := time.Unix(1_800_000_000, 0)
	now := start
	a := New(st)
	a.Now = func() time.Time { return now }
	a.Billing = &Billing{URL: front.URL, Token: "cell-tok"}
	ctx := context.Background()
	if _, err := a.BillingState(ctx); err != nil {
		t.Fatal(err)
	}
	f.answer.Store("")
	for sec := 31; sec < 91; sec += 5 {
		now = start.Add(time.Duration(sec) * time.Second)
		s, err := a.BillingState(ctx)
		if err != nil || s.State != "trialing" {
			t.Fatalf("at %ds: %+v %v", sec, s, err)
		}
		want := int32(2)
		if sec >= 61 {
			want = 3
		}
		if f.calls.Load() != want {
			t.Fatalf("at %ds: %d calls, want %d", sec, f.calls.Load(), want)
		}
	}
}
