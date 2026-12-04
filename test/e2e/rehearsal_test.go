//go:build e2e

package e2e

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/server"
)

func TestE2ERehearsal(t *testing.T) {
	if _, err := os.Stat("/var/lib/docker"); err != nil {
		t.Skip("the agent reads free space on the Docker data root; run with -v /var/lib/docker:/var/lib/docker:ro")
	}
	b := setupApp(t, "pgnote")
	b.withDB()
	if _, err := run(t, "", "env", "set", "hello", "DATABASE_URL", "--ref", "notes-db.url"); err != nil {
		t.Fatal(err)
	}
	if err := b.deploy(); err != nil {
		t.Fatal(err)
	}
	s3(t)
	if err := server.Run(context.Background(), []string{"--data", filepath.Join(b.dir, "data"), "--etc", filepath.Join(b.dir, "etc"),
		"storage", "set", "http://127.0.0.1:19000", "backups", "yawltest", "yawltest-secret", "us-east-1"}, "dev"); err != nil {
		t.Fatal(err)
	}
	if out, err := run(t, "", "db", "backup", "notes-db"); err != nil {
		t.Fatalf("backup: %v\n%s", err, out)
	}
	b.editYAML("    health_timeout: 30s\n", "    health_timeout: 30s\n    release: [/pgnote, migrate]\n")
	b.commit("ok", "v2")
	out, err := run(t, "", "deploy", "hello")
	if err != nil || !strings.Contains(out, "rehearse ok") || !strings.Contains(out, "Rehearsed on a copy of notes-db from its backup of ") {
		t.Fatalf("deploy v2: %v\n%s", err, out)
	}
	t.Logf("v2:\n%s", out)

	if _, err := run(t, "", "env", "set", "hello", "MIGRATE_FAIL=1"); err != nil {
		t.Fatal(err)
	}
	b.commit("ok", "v3")
	out, err = run(t, "", "deploy", "hello")
	if err == nil || !strings.Contains(err.Error(), "Rehearsal: the release exited with code 1 on a copy of notes-db: migration failed. Production was not touched.") {
		t.Fatalf("deploy v3: %v\n%s", err, out)
	}
	var steps string
	b.store().DB.QueryRow(`SELECT group_concat(s.step, ',') FROM deploy_steps s WHERE s.deploy_id = (SELECT id FROM deploys ORDER BY created_at DESC LIMIT 1)`).Scan(&steps)
	if steps != "build,rehearse" {
		t.Fatalf("steps after a failed rehearsal: %s", steps)
	}
	rt, _ := runtime.NewDocker()
	if left, err := rt.List(context.Background(), map[string]string{"yawl.rehearsal": "1"}); err != nil || len(left) != 0 {
		t.Fatalf("rehearsal containers left: %+v %v", left, err)
	}
	if v, _ := get(); v != "no notes" {
		t.Fatalf("the live version stopped answering: %q", v)
	}
}
