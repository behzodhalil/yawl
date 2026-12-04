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

func TestRewriteResultLeavesTakenResultAlone(t *testing.T) {
	dir := t.TempDir()
	taken, err := rewriteResult(dir, Result{To: "0.1.27", Outcome: "rolled_back", Reason: "x; restart failed: masked"})
	if err != nil || !taken {
		t.Fatalf("taken %v err %v", taken, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ResultFile)); !os.IsNotExist(err) {
		t.Fatalf("result made again after it was taken: %v", err)
	}
}

func TestRewriteResultReplacesInPlace(t *testing.T) {
	dir := t.TempDir()
	long := Result{From: "0.1.26", To: "0.1.27", Outcome: "rolled_back", Reason: "no answer in 2 minutes; restart failed: masked", At: 1}
	short := Result{To: "0.1.27", Outcome: "ok"}
	for _, r := range []Result{short, long, short} {
		if err := WriteResult(dir, Result{To: "0.1.27", Outcome: "rolled_back", Reason: "stopped answering"}); err != nil {
			t.Fatal(err)
		}
		if taken, err := rewriteResult(dir, r); err != nil || taken {
			t.Fatalf("taken %v err %v", taken, err)
		}
		if got, err := ReadResult(filepath.Join(dir, ResultFile)); err != nil || got != r {
			t.Fatalf("%+v %v, want %+v", got, err, r)
		}
	}
}
