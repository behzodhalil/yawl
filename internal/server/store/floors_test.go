package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func withFloors(t *testing.T, f ...rollbackFloor) {
	t.Helper()
	old := rollbackFloors
	rollbackFloors = f
	t.Cleanup(func() { rollbackFloors = old })
}

func TestFloorNoneToday(t *testing.T) {
	s := open(t)
	if got, err := s.Floor(context.Background(), "0.1.27"); err != nil || got != "" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestFloorFromAppliedMigration(t *testing.T) {
	s := open(t)
	withFloors(t,
		rollbackFloor{Migration: 1, NoOlderThan: "0.1.20"},
		rollbackFloor{Migration: 2, NoOlderThan: "0.1.9"},
		rollbackFloor{Migration: 9999, NoOlderThan: "9.0.0"},
	)
	if got, err := s.Floor(context.Background(), "0.1.27"); err != nil || got != "0.1.20" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestFloorFromRelease(t *testing.T) {
	s := open(t)
	withFloors(t, rollbackFloor{Migration: 9999, Since: "0.1.25", NoOlderThan: "0.1.25"})
	for current, want := range map[string]string{"0.1.24": "", "0.1.25": "0.1.25", "0.1.27": "0.1.25"} {
		if got, err := s.Floor(context.Background(), current); err != nil || got != want {
			t.Errorf("%s: %q %v", current, got, err)
		}
	}
}

func TestFloorFileWrittenBeforeDestructiveMigration(t *testing.T) {
	withFloors(t, rollbackFloor{Migration: 51, NoOlderThan: "0.1.30"}, rollbackFloor{Migration: 52, NoOlderThan: "0.1.28"})
	dir := t.TempDir()
	if err := writeFloorIfPending(dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(FloorFile(dir)); !os.IsNotExist(err) {
		t.Fatalf("written with nothing pending: %v", err)
	}
	if err := writeFloorIfPending(dir, []int64{51, 52}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "update-floor.json"))
	if string(b) != `{"floor":"0.1.30"}` {
		t.Fatalf("%s", b)
	}
}

func TestOpenWritesFloorFileForPendingFloor(t *testing.T) {
	withFloors(t, rollbackFloor{Migration: 9999, NoOlderThan: "0.1.30"})
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "yawl.db"))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if b, _ := os.ReadFile(FloorFile(dir)); string(b) != `{"floor":"0.1.30"}` {
		t.Fatalf("%s", b)
	}
}

func TestFloorFileKeepsHigherExistingFloor(t *testing.T) {
	withFloors(t, rollbackFloor{Migration: 51, NoOlderThan: "0.1.28"}, rollbackFloor{Migration: 52, NoOlderThan: "0.1.40"})
	dir := t.TempDir()
	if err := os.WriteFile(FloorFile(dir), []byte(`{"floor":"0.1.30"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		pending []int64
		want    string
	}{{[]int64{51}, `{"floor":"0.1.30"}`}, {[]int64{52}, `{"floor":"0.1.40"}`}} {
		if err := writeFloorIfPending(dir, c.pending); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(FloorFile(dir))
		if err != nil || string(b) != c.want {
			t.Fatalf("pending %v: %s %v, want %s", c.pending, b, err, c.want)
		}
	}
	if _, err := os.Stat(FloorFile(dir) + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp file left: %v", err)
	}
}
