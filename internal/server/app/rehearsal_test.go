package app

import (
	"context"
	"strings"
	"testing"
)

const rehearsedFile = `
project: acme
environment: production
server: hel1
services:
  - {name: api, kind: web, repo: "https://x/api", release: ["/app/migrate"], rehearse: false}
`

func TestRehearseSwitchRoundTrips(t *testing.T) {
	st, _ := seed(t)
	a, ctx := New(st), context.Background()
	on := strings.Replace(rehearsedFile, ", rehearse: false", "", 1)
	if _, err := a.Apply(ctx, parse(t, on), "owner", false); err != nil {
		t.Fatal(err)
	}
	s, _ := st.Q.GetServiceByName(ctx, dbName("acme", "production", "api"))
	if s.Rehearse != 1 {
		t.Fatalf("a new service rehearses by default: %d", s.Rehearse)
	}
	settingsAt := s.SettingsAt
	ch, err := a.Apply(ctx, parse(t, rehearsedFile), "owner", false)
	if err != nil || len(ch) != 1 || ch[0].Detail != "rehearse true -> false" {
		t.Fatalf("%+v %v", ch, err)
	}
	s, _ = st.Q.GetServiceByName(ctx, dbName("acme", "production", "api"))
	f, _ := a.CurrentFile(ctx, "acme", "production")
	if s.Rehearse != 0 || f.Services[0].RehearseOn() || s.SettingsAt != settingsAt {
		t.Fatalf("rehearse %d, spec %v, settings_at %d", s.Rehearse, f.Services[0].Rehearse, s.SettingsAt)
	}
	if _, err := a.Apply(ctx, parse(t, on), "owner", false); err != nil {
		t.Fatal(err)
	}
	if s, _ = st.Q.GetServiceByName(ctx, dbName("acme", "production", "api")); s.Rehearse != 1 {
		t.Fatal("switching rehearsal back on did not stick")
	}
}

func TestCopyKeepsRehearsalOff(t *testing.T) {
	st, a := seedMove(t, true)
	ctx := context.Background()
	st.DB.Exec(`INSERT INTO environments (id, project_id, name, server_id, created_at, updated_at) VALUES ('env_qa', 'prj_1', 'qa', 'srv_1', 1, 1)`)
	st.DB.Exec(`UPDATE services SET rehearse = 0 WHERE id = 'svc_api'`)
	id, err := a.CopyService(ctx, "svc_api", "acme", "qa", nil, "", false, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Q.GetService(ctx, id); s.Rehearse != 0 {
		t.Fatal("the copy rehearses although the original does not")
	}
}

func TestRehearseAskedSurvivesASupersedingPush(t *testing.T) {
	st, _ := seed(t)
	a, ctx := New(st), context.Background()
	if _, err := a.Apply(ctx, parse(t, rehearsedFile), "owner", false); err != nil {
		t.Fatal(err)
	}
	s, _ := st.Q.GetServiceByName(ctx, dbName("acme", "production", "api"))
	first, err := a.DeployWith(ctx, s.ID, "", "owner", DeployFlags{Rehearse: true})
	if err != nil {
		t.Fatal(err)
	}
	second, err := a.Deploy(ctx, s.ID, "abc", "github")
	if err != nil {
		t.Fatal(err)
	}
	d1, _ := st.Q.GetDeploy(ctx, first)
	d2, _ := st.Q.GetDeploy(ctx, second)
	if d1.Rehearse != 1 || d2.Rehearse != 1 || d2.NoCache != 0 {
		t.Fatalf("first %d, second %d, no cache %d", d1.Rehearse, d2.Rehearse, d2.NoCache)
	}
	third, _ := a.Deploy(ctx, s.ID, "def", "github")
	if d, _ := st.Q.GetDeploy(ctx, third); d.Rehearse != 1 {
		t.Fatal("the request was lost on the second supersede")
	}
}
