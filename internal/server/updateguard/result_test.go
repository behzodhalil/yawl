package updateguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrevRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := WritePrev(dir, Prev{Version: "0.1.26"}); err != nil {
		t.Fatal(err)
	}
	p, err := ReadPrev(dir)
	if err != nil || p.Version != "0.1.26" {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := ReadPrev(t.TempDir()); !os.IsNotExist(err) {
		t.Fatalf("%v", err)
	}
}

func TestResultRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := Result{From: "0.1.26", To: "0.1.27", Outcome: "rolled_back", Reason: "stopped answering", At: 1700000000}
	if err := WriteResult(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadResult(filepath.Join(dir, ResultFile))
	if err != nil || got != want {
		t.Fatalf("%+v %v", got, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, ResultFile))
	for _, key := range []string{`"from"`, `"to"`, `"outcome"`, `"reason"`, `"at"`} {
		if !strings.Contains(string(b), key) {
			t.Fatalf("%s missing in %s", key, b)
		}
	}
	if strings.Contains(string(b), "journal") {
		t.Fatalf("journal written: %s", b)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}
