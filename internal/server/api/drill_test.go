package api

import (
	"encoding/json"
	"strings"
	"testing"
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
	if json.Unmarshal(b, &st); st.Supported {
		t.Fatalf("mysql supported: %s", b)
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
	if res, _ := call(t, srv, tok, "PUT", "/api/services/acme/production/my/drill", `{"enabled":true}`); res.StatusCode != 400 {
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
