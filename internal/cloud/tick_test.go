package cloud

import (
	"bytes"
	"context"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func captureLog(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestTickLogsSilentCells(t *testing.T) {
	f := newFront(t, nil)
	f.person(t, "c1").post("/new", url.Values{"name": {"old"}, "terms": {"on"}})
	f.person(t, "c2").post("/new", url.Values{"name": {"fresh"}, "terms": {"on"}})
	now := time.Now()
	st := f.st(t)
	st.db.Exec(`UPDATE cells SET seen_at = ? WHERE name = 'old'`, now.Add(-2*time.Hour).UnixMilli())
	st.db.Exec(`UPDATE cells SET seen_at = ? WHERE name = 'fresh'`, now.Add(-10*time.Minute).UnixMilli())
	buf := captureLog(t)
	f.tick(context.Background(), now)
	out := buf.String()
	if !strings.Contains(out, "cloud: cells have not asked for billing in an hour") || !strings.Contains(out, "cells=old") || strings.Contains(out, "fresh") {
		t.Fatalf("%s", out)
	}
}

func TestRefusedTokenIsLogged(t *testing.T) {
	f, _ := billingFront(t)
	f.person(t, "c1").post("/new", url.Values{"name": {"acme"}, "terms": {"on"}})
	buf := captureLog(t)
	cellAsksWith(t, f, "acme", "wrong", "")
	if out := buf.String(); !strings.Contains(out, "cloud: a cell's billing token was refused") || !strings.Contains(out, "name=acme") {
		t.Fatalf("%s", out)
	}
}

func TestSessionKeyRefusesWhenCellsExist(t *testing.T) {
	f := newFront(t, nil)
	cfg := Config{Data: f.data, Image: "registry.test/yawl:0.1.0", Cells: f.cells}
	if _, _, err := NewFront(cfg); err != nil {
		t.Fatal(err)
	}
	f.person(t, "c1").post("/new", url.Values{"name": {"acme"}, "terms": {"on"}})
	os.Remove(filepath.Join(f.data, "session.key"))
	_, _, err := NewFront(cfg)
	if err == nil || err.Error() != "session.key is missing but cells exist; restore it from the front's backup, or every cell's billing token stops matching" {
		t.Fatalf("%v", err)
	}
	f.st(t).db.Exec(`DELETE FROM cells`)
	if _, _, err := NewFront(cfg); err != nil {
		t.Fatal(err)
	}
}
