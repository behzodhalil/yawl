package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeployPrintsTheRehearsalReport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST":
			io.WriteString(w, `{"deploy_id":"dep_r"}`)
		case r.URL.Path == "/api/deploys/dep_r/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, `data: {"id":"dep_r","service":"api","state":"live","steps":[{"step":"rehearse","state":"ok","output":"Rehearsed on a copy of acme-db from its backup of 2026-12-05 03:00 UTC.\nwarning: public.users was locked against reads and writes for 6.2 s"}]}`+"\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("YAWL_CONFIG", filepath.Join(dir, "config.json"))
	stdin = strings.NewReader("")
	Run(context.Background(), "login", []string{srv.URL, "--token", "tok"})
	os.WriteFile(filepath.Join(dir, "yawl.yaml"), []byte("project: acme\nenvironment: production\nserver: hel1\nservices:\n  - {name: api, kind: worker, image: x}\n"), 0o644)
	t.Chdir(dir)
	out := &bytes.Buffer{}
	stdout = out
	if err := Run(context.Background(), "deploy", []string{"api", "--rehearse"}); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"  rehearse ok", "  Rehearsed on a copy of acme-db from its backup of 2026-12-05 03:00 UTC.", "  warning: public.users was locked"} {
		if !strings.Contains(out.String(), l) {
			t.Fatalf("%q lacks %q", out, l)
		}
	}
}
