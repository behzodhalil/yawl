package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCLIUpdateWaitsForTheNewVersion(t *testing.T) {
	current, gets := "1.1.0", 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/update":
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), `"version":"1.2.0"`) {
				http.Error(w, "bad body "+string(b), 400)
				return
			}
			w.WriteHeader(202)
			io.WriteString(w, `{"version":"1.2.0"}`)
		case "GET /api/update":
			if gets++; gets == 2 {
				current = "1.2.0"
			}
			io.WriteString(w, `{"current":"`+current+`"}`)
		}
	}))
	defer srv.Close()
	t.Setenv("YAWL_CONFIG", filepath.Join(t.TempDir(), "c.json"))
	out := &bytes.Buffer{}
	SetIO(out, strings.NewReader(""))
	Run(context.Background(), "login", []string{srv.URL, "--token", "tok"})
	updatePoll = time.Millisecond
	if err := Run(context.Background(), "update", []string{"--version", "v1.2.0"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Updating to v1.2.0. The panel restarts; apps keep running.") || !strings.Contains(out.String(), "The panel runs v1.2.0.") {
		t.Fatalf("%q", out.String())
	}
}

func cliUpdateAgainst(t *testing.T, states []string) (string, error) {
	t.Helper()
	gets := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/update":
			w.WriteHeader(202)
			io.WriteString(w, `{"version":"1.2.0"}`)
		case "GET /api/update":
			io.WriteString(w, states[min(gets, len(states)-1)])
			gets++
		}
	}))
	defer srv.Close()
	t.Setenv("YAWL_CONFIG", filepath.Join(t.TempDir(), "c.json"))
	out := &bytes.Buffer{}
	SetIO(out, strings.NewReader(""))
	Run(context.Background(), "login", []string{srv.URL, "--token", "tok"})
	updatePoll = time.Millisecond
	err := Run(context.Background(), "update", []string{"--version", "v1.2.0"})
	return out.String(), err
}

func TestCLIUpdateWaitsWhileChecked(t *testing.T) {
	out, err := cliUpdateAgainst(t, []string{
		`{"current":"1.1.0"}`,
		`{"current":"1.2.0","checking":true}`,
		`{"current":"1.2.0","checking":true}`,
		`{"current":"1.2.0","checking":false}`,
	})
	if err != nil || !strings.Contains(out, "Checking v1.2.0") || !strings.HasSuffix(out, "The panel runs v1.2.0.\n") {
		t.Fatalf("%q %v", out, err)
	}
}

func TestCLIUpdateSaysItWentBack(t *testing.T) {
	stale := `"result":{"from":"1.1.0","to":"1.2.0","outcome":"rolled_back","reason":"old","at":1}`
	out, err := cliUpdateAgainst(t, []string{
		`{"current":"1.1.0",` + stale + `}`,
		`{"current":"1.1.0",` + stale + `}`,
		`{"current":"1.2.0","checking":true,` + stale + `}`,
		`{"current":"1.1.0","checking":false,"result":{"from":"1.1.0","to":"1.2.0","outcome":"rolled_back","reason":"no answer in 2 minutes","at":2}}`,
	})
	if err == nil || err.Error() != "the update to v1.2.0 did not come up; the panel went back to v1.1.0: no answer in 2 minutes" ||
		strings.Contains(out, "The panel runs") {
		t.Fatalf("%q %v", out, err)
	}
}

func TestCLIUpdateStopsWhenStateUnreadable(t *testing.T) {
	posted := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/update":
			posted = true
			w.WriteHeader(202)
			io.WriteString(w, `{"version":"1.2.0"}`)
		case "GET /api/update":
			http.Error(w, "database is locked", 500)
		}
	}))
	defer srv.Close()
	t.Setenv("YAWL_CONFIG", filepath.Join(t.TempDir(), "c.json"))
	SetIO(&bytes.Buffer{}, strings.NewReader(""))
	Run(context.Background(), "login", []string{srv.URL, "--token", "tok"})
	err := Run(context.Background(), "update", []string{"--version", "v1.2.0"})
	if err == nil || !strings.Contains(err.Error(), "database is locked") || posted {
		t.Fatalf("err %v posted %v", err, posted)
	}
}
