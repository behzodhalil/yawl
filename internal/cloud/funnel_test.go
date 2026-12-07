package cloud

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func adminGet(t *testing.T, f *frontWorld, path, token string) (int, string, string) {
	req, _ := http.NewRequest("GET", f.srv.URL+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, strings.TrimSpace(string(b)), res.Header.Get("Content-Type")
}

func TestFunnelByWeek(t *testing.T) {
	f, _ := billingFront(t)
	db := f.st(t).db
	at := func(s string) int64 {
		d, _ := time.Parse("2006-01-02 15:04", s)
		return d.UnixMilli()
	}
	db.Exec(`INSERT INTO accounts (id, github_id, login, created_at, panel_at, server_at, deploy_at, card_at) VALUES (1, 1, 'a', ?, 5, 5, 5, 5)`, at("2026-12-15 10:00"))
	db.Exec(`INSERT INTO accounts (id, github_id, login, created_at, panel_at) VALUES (2, 2, 'b', ?, 5)`, at("2026-12-20 23:59"))
	db.Exec(`INSERT INTO accounts (id, github_id, login, created_at) VALUES (3, 3, 'c', ?)`, at("2026-12-21 00:00"))
	db.Exec(`INSERT INTO billing (account_id, trial_ends, status, subscription_id) VALUES (1, 0, 'active', 'sub_1')`)
	code, body, typ := adminGet(t, f, "/admin/funnel", "admin-tok")
	want := `[{"week":"2026-12-14","signups":2,"panels":2,"servers":1,"deploys":1,"cards":1,"paying":1},{"week":"2026-12-21","signups":1,"panels":0,"servers":0,"deploys":0,"cards":0,"paying":0}]`
	if code != 200 || body != want || typ != "application/json" {
		t.Fatalf("%d %s %s", code, body, typ)
	}
}

func TestFunnelNeedsAdminToken(t *testing.T) {
	f, _ := billingFront(t)
	if code, _, _ := adminGet(t, f, "/admin/funnel", ""); code != 401 {
		t.Fatalf("%d", code)
	}
	if code, _, _ := adminGet(t, f, "/admin/funnel", "wrong"); code != 401 {
		t.Fatalf("%d", code)
	}
}
