package store

import (
	"testing"
	"testing/fstest"
)

func TestMigrationsStayAdditive(t *testing.T) {
	bad, err := destructiveUps(migrations)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range bad {
		if !declaresFloor(n) {
			t.Errorf("migration %d drops or renames without a rollbackFloors entry", n)
		}
	}
}

func TestAdditiveCheckCatchesDrop(t *testing.T) {
	fsys := fstest.MapFS{"migrations/0007_x.sql": {Data: []byte("-- +goose Up\nALTER TABLE x DROP COLUMN y;\n-- +goose Down\nSELECT 1;\n")}}
	bad, err := destructiveUps(fsys)
	if err != nil || len(bad) != 1 || bad[0] != 7 || declaresFloor(7) {
		t.Fatalf("%v %v", bad, err)
	}
	withFloors(t, rollbackFloor{Migration: 7, NoOlderThan: "1.0.0"})
	if !declaresFloor(7) {
		t.Fatal("listed migration not recognised")
	}
}

func TestAdditiveCheckIgnoresDownSection(t *testing.T) {
	fsys := fstest.MapFS{"migrations/0008_x.sql": {Data: []byte("-- +goose Up\nALTER TABLE x ADD COLUMN y;\n-- +goose Down\nALTER TABLE x DROP COLUMN y;\n")}}
	if bad, err := destructiveUps(fsys); err != nil || len(bad) != 0 {
		t.Fatalf("%v %v", bad, err)
	}
}

func TestAdditiveCheckIgnoresLowercaseDownSection(t *testing.T) {
	fsys := fstest.MapFS{"migrations/0009_x.sql": {Data: []byte("-- +goose up\nALTER TABLE x ADD COLUMN y;\n-- +goose down\nALTER TABLE x DROP COLUMN y;\n")}}
	if bad, err := destructiveUps(fsys); err != nil || len(bad) != 0 {
		t.Fatalf("%v %v", bad, err)
	}
}
