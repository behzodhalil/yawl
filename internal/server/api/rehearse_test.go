package api

import (
	"encoding/json"
	"testing"

	"github.com/behzodhalil/yawl/internal/spec"
)

func TestFormCarriesTheRehearseSwitch(t *testing.T) {
	off := false
	f := formOf(spec.Service{Name: "api", Kind: spec.KindWeb, Rehearse: &off})
	if !f.NoRehearse {
		t.Fatal("the form shows rehearsal on")
	}
	s, err := f.spec()
	if err != nil || s.RehearseOn() {
		t.Fatalf("%v %v", s.Rehearse, err)
	}
	f.NoRehearse = false
	if s, _ := f.spec(); s.Rehearse != nil {
		t.Fatal("rehearsal on must leave the spec unset")
	}
}

func TestAPIDeployWithRehearsal(t *testing.T) {
	srv, tok := setup(t)
	call(t, srv, tok, "POST", "/api/apply", yaml)
	_, b := call(t, srv, tok, "POST", "/api/services/acme/production/api/deploys", `{"commit":"","rehearse":true}`)
	var out struct {
		DeployID string `json:"deploy_id"`
	}
	json.Unmarshal(b, &out)
	var rehearse, noCache int
	testDB.QueryRow(`SELECT rehearse, no_cache FROM deploys WHERE id = ?`, out.DeployID).Scan(&rehearse, &noCache)
	if rehearse != 1 || noCache != 0 {
		t.Fatalf("rehearse %d no_cache %d (%s)", rehearse, noCache, b)
	}
}
