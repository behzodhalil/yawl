package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/behzodhalil/yawl/internal/server/store/db"
)

const pgYAML = "project: acme\nenvironment: production\nserver: hel1\nservices:\n  - {name: db, kind: postgres}\n  - {name: my, kind: mysql}\n"

func TestDrillRunNow(t *testing.T) {
	srv, tok := setup(t)
	call(t, srv, tok, "POST", "/api/apply", pgYAML)
	testDB.Exec(`INSERT OR IGNORE INTO env_vars (id, environment_id, service_id, key, agent_box, recovery_box, created_at, updated_at) SELECT 'v_url', environment_id, id, 'URL', 'u', 'r', 1, 1 FROM services WHERE name = 'db'`)
	res, b := call(t, srv, tok, "POST", "/api/services/acme/production/db/drills", "")
	var out struct{ ID string }
	if json.Unmarshal(b, &out); res.StatusCode != 200 || !strings.HasPrefix(out.ID, "drl_") {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	var backups, drills int
	var backupOfDrill string
	testDB.QueryRow(`SELECT COUNT(*) FROM backups WHERE state = 'queued'`).Scan(&backups)
	testDB.QueryRow(`SELECT COUNT(*), MAX(backup_id) FROM drills`).Scan(&drills, &backupOfDrill)
	var queued string
	testDB.QueryRow(`SELECT id FROM backups`).Scan(&queued)
	if backups != 1 || drills != 1 || backupOfDrill != queued {
		t.Fatalf("backups %d drills %d on %q, want on %q", backups, drills, backupOfDrill, queued)
	}
	_, b = call(t, srv, tok, "GET", "/api/services/acme/production/db/drills", "")
	var st DrillStatusView
	json.Unmarshal(b, &st)
	if !st.Supported || !st.Enabled || !st.PanelEnabled || len(st.Drills) != 1 || st.Drills[0].ID != out.ID || st.LastOK != nil {
		t.Fatalf("%s", b)
	}
	_, b = call(t, srv, tok, "GET", "/api/services/acme/production/my/drills", "")
	if json.Unmarshal(b, &st); !st.Supported || !st.Enabled {
		t.Fatalf("mysql not supported: %s", b)
	}
}

func TestDrillSwitches(t *testing.T) {
	srv, tok := setup(t)
	call(t, srv, tok, "POST", "/api/apply", pgYAML)
	if res, b := call(t, srv, tok, "PUT", "/api/services/acme/production/db/drill", `{"enabled":false}`); res.StatusCode != 200 {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	var on int
	testDB.QueryRow(`SELECT drill FROM services WHERE name = 'db'`).Scan(&on)
	if on != 0 {
		t.Fatal("services.drill still 1")
	}
	if res, _ := call(t, srv, tok, "PUT", "/api/services/acme/production/my/drill", `{"enabled":false}`); res.StatusCode != 200 {
		t.Fatalf("mysql switch: %d", res.StatusCode)
	}
	if _, b := call(t, srv, tok, "GET", "/api/settings/drill", ""); strings.TrimSpace(string(b)) != `{"enabled":true}` {
		t.Fatalf("%s", b)
	}
	call(t, srv, tok, "PUT", "/api/settings/drill", `{"enabled":false}`)
	if _, b := call(t, srv, tok, "GET", "/api/settings/drill", ""); strings.TrimSpace(string(b)) != `{"enabled":false}` {
		t.Fatalf("%s", b)
	}
}

func TestViewerCannotRunDrill(t *testing.T) {
	srv, tok := setup(t)
	call(t, srv, tok, "POST", "/api/apply", pgYAML)
	view := memberToken(t, srv, tok, "viewer@acme.uz", "viewer")
	if res, _ := call(t, srv, view, "POST", "/api/services/acme/production/db/drills", ""); res.StatusCode != 403 {
		t.Fatalf("viewer POST: %d", res.StatusCode)
	}
	if res, _ := call(t, srv, view, "GET", "/api/services/acme/production/db/drills", ""); res.StatusCode != 200 {
		t.Fatalf("viewer GET: %d", res.StatusCode)
	}
}

func TestDrillRunNowRefusedWhenOff(t *testing.T) {
	srv, tok := setup(t)
	call(t, srv, tok, "POST", "/api/apply", pgYAML)
	call(t, srv, tok, "PUT", "/api/settings/drill", `{"enabled":false}`)
	if res, b := call(t, srv, tok, "POST", "/api/services/acme/production/db/drills", ""); res.StatusCode != 400 || strings.TrimSpace(string(b)) != "restore drills are off" {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
}

func TestDrillSwitchesAreAdminOnly(t *testing.T) {
	srv, tok := setup(t)
	call(t, srv, tok, "POST", "/api/apply", pgYAML)
	dev := memberToken(t, srv, tok, "dev@acme.uz", "developer")
	for _, path := range []string{"/api/settings/drill", "/api/services/acme/production/db/drill"} {
		if res, _ := call(t, srv, dev, "PUT", path, `{"enabled":false}`); res.StatusCode != 403 {
			t.Fatalf("developer PUT %s: %d", path, res.StatusCode)
		}
		if res, b := call(t, srv, tok, "PUT", path, `{"enabled":false}`); res.StatusCode != 200 {
			t.Fatalf("admin PUT %s: %d %s", path, res.StatusCode, b)
		}
	}
}

func TestDrillRunNowDBErrorIs500(t *testing.T) {
	srv, tok := setup(t)
	call(t, srv, tok, "POST", "/api/apply", pgYAML)
	if res, b := call(t, srv, tok, "POST", "/api/services/acme/production/db/drills", ""); res.StatusCode != 400 || strings.TrimSpace(string(b)) != "db has not been created yet; deploy it first" {
		t.Fatalf("not created: %d %s", res.StatusCode, b)
	}
	testDB.Exec(`INSERT OR IGNORE INTO env_vars (id, environment_id, service_id, key, agent_box, recovery_box, created_at, updated_at) SELECT 'v_url', environment_id, id, 'URL', 'u', 'r', 1, 1 FROM services WHERE name = 'db'`)
	if _, err := testDB.Exec(`CREATE TRIGGER drills_broken BEFORE INSERT ON drills BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	if res, b := call(t, srv, tok, "POST", "/api/services/acme/production/db/drills", ""); res.StatusCode != 500 || !strings.Contains(string(b), "disk I/O error") {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if res, b := call(t, srv, tok, "POST", "/api/services/acme/production/my/drills", ""); res.StatusCode != 400 ||
		strings.TrimSpace(string(b)) != "my has not been created yet; deploy it first" {
		t.Fatalf("mysql: %d %s", res.StatusCode, b)
	}
}

func TestDrillsUnreadableLastOKIs500(t *testing.T) {
	srv, tok := setup(t)
	call(t, srv, tok, "POST", "/api/apply", pgYAML)
	if _, err := testDB.Exec(`INSERT INTO drills (id, service_id, backup_id, server_id, state, restore_ms, created_at, updated_at)
		SELECT 'drl_bad', id, 'bak_1', 'srv_1', 'ok', 'not a number', 1, 1 FROM services WHERE name = 'db'`); err != nil {
		t.Fatal(err)
	}
	if _, err := testDB.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 30)
		INSERT INTO drills (id, service_id, backup_id, server_id, state, created_at, updated_at)
		SELECT 'drl_' || i, s.id, 'bak_1', 'srv_1', 'failed', 100 + i, 100 + i FROM n, services s WHERE s.name = 'db'`); err != nil {
		t.Fatal(err)
	}
	if res, b := call(t, srv, tok, "GET", "/api/services/acme/production/db/drills", ""); res.StatusCode != 500 {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
}

func TestDrillVolumeParam(t *testing.T) {
	srv, tok := setup(t)
	call(t, srv, tok, "POST", "/api/apply", "project: acme\nenvironment: production\nserver: hel1\nservices:\n  - {name: api, kind: web, repo: \"https://x/y\", volumes: [{name: uploads, path: /u}]}\n")
	testDB.Exec(`UPDATE services SET current_deploy_id = 'dep_1' WHERE name = 'api'`)
	res, b := call(t, srv, tok, "POST", "/api/services/acme/production/api/drills", `{"volume":"uploads"}`)
	var out struct{ ID string }
	if json.Unmarshal(b, &out); res.StatusCode != 200 || !strings.HasPrefix(out.ID, "drl_") {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	var volume, backupVolume string
	testDB.QueryRow(`SELECT d.volume, b.volume FROM drills d JOIN backups b ON b.id = d.backup_id WHERE d.id = ?`, out.ID).Scan(&volume, &backupVolume)
	if volume != "uploads" || backupVolume != "uploads" {
		t.Fatalf("drill on %q, backup of %q", volume, backupVolume)
	}
	var st DrillStatusView
	_, b = call(t, srv, tok, "GET", "/api/services/acme/production/api/drills?volume=uploads", "")
	if json.Unmarshal(b, &st); !st.Supported || !st.Enabled || len(st.Drills) != 1 || st.Drills[0].ID != out.ID {
		t.Fatalf("%s", b)
	}
	st = DrillStatusView{}
	_, b = call(t, srv, tok, "GET", "/api/services/acme/production/api/drills", "")
	if json.Unmarshal(b, &st); st.Supported || len(st.Drills) != 0 {
		t.Fatalf("no volume: %s", b)
	}
	if res, b := call(t, srv, tok, "POST", "/api/services/acme/production/api/drills", `{"volume":"nope"}`); res.StatusCode != 400 ||
		strings.TrimSpace(string(b)) != "restore drills are for databases and backed-up volumes; api has no volume nope" {
		t.Fatalf("unknown volume: %d %s", res.StatusCode, b)
	}
	if res, b := call(t, srv, tok, "POST", "/api/services/acme/production/api/drills", `{"volume":`); res.StatusCode != 400 {
		t.Fatalf("bad body: %d %s", res.StatusCode, b)
	}
}

func TestDrillRunNowOnUndeployedOrBackuplessTarget(t *testing.T) {
	srv, tok := setup(t)
	call(t, srv, tok, "POST", "/api/apply", "project: acme\nenvironment: production\nserver: hel1\nservices:\n  - {name: api, kind: web, repo: \"https://x/y\", volumes: [{name: uploads, path: /u}]}\n  - {name: cache, kind: valkey}\n")
	testDB.Exec(`INSERT OR IGNORE INTO env_vars (id, environment_id, service_id, key, agent_box, recovery_box, created_at, updated_at) SELECT 'v_url', environment_id, id, 'URL', 'u', 'r', 1, 1 FROM services WHERE name = 'cache'`)
	for _, c := range []struct{ path, body, want string }{
		{"api", `{"volume":"uploads"}`, "api has not been deployed yet; deploy it first"},
		{"cache", "", "restore drills are for databases and backed-up volumes; cache has backups off"},
	} {
		if res, b := call(t, srv, tok, "POST", "/api/services/acme/production/"+c.path+"/drills", c.body); res.StatusCode != 400 || strings.TrimSpace(string(b)) != c.want {
			t.Errorf("%s: %d %s", c.path, res.StatusCode, b)
		}
	}
	var st DrillStatusView
	for path, reason := range map[string]string{
		"api/drills?volume=uploads": "api has not been deployed yet; deploy it first",
		"cache/drills":              "restore drills are for databases and backed-up volumes; cache has backups off",
	} {
		st = DrillStatusView{Supported: true}
		_, b := call(t, srv, tok, "GET", "/api/services/acme/production/"+path, "")
		if json.Unmarshal(b, &st); st.Supported || st.Reason != reason {
			t.Errorf("%s: %s", path, b)
		}
	}
	var n int
	testDB.QueryRow(`SELECT COUNT(*) FROM drills`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d drills queued", n)
	}
	testDB.Exec(`UPDATE services SET backup = 1 WHERE name = 'cache'`)
	if res, b := call(t, srv, tok, "POST", "/api/services/acme/production/cache/drills", ""); res.StatusCode != 200 {
		t.Fatalf("cache with backups on: %d %s", res.StatusCode, b)
	}
}

func TestDrillViewCountsPerKind(t *testing.T) {
	for _, c := range []struct {
		kind, volume, rows, want string
	}{
		{"postgres", "", `{"public.a":3,"public.b":0}`, `"tables":2`},
		{"mysql", "", `{"app.keys":1}`, `"tables":1`},
		{"valkey", "", `{"keys":100}`, `"keys":100`},
		{"valkey", "", `{"keys":0}`, `"keys":0`},
		{"web", "uploads", `{"files":4,"bytes":100}`, `"files":4`},
		{"web", "uploads", `{"files":0,"bytes":0}`, `"files":0`},
	} {
		b, _ := json.Marshal(drillView(db.Drill{ID: "drl_1", State: "ok", Volume: c.volume, TablesJson: c.rows}, c.kind))
		got := string(b)
		if !strings.Contains(got, c.want) || c.want[1:5] != "tabl" && strings.Contains(got, `"tables"`) {
			t.Errorf("%s %s %s: %s, want %s", c.kind, c.volume, c.rows, got, c.want)
		}
	}
}
