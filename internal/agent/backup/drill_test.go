package backup

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/behzodhalil/yawl/internal/agent/runtime"
)

func TestDrillStreamParsesCounts(t *testing.T) {
	enc, id := encrypted(t, []byte("PGDMP the dump"))
	rt := &runtime.Fake{OnRun: func(_ runtime.ContainerSpec, stdin []byte) (string, int, string, error) {
		if string(stdin) != "PGDMP the dump" {
			return "", 1, "stdin " + string(stdin), nil
		}
		return "{\"public.users\":42}\n", 0, "", nil
	}}
	rows, err := drillStream(context.Background(), rt, runtime.ContainerSpec{Cmd: []string{"sh"}}, bytes.NewReader(enc.Bytes()), id, sumOf(enc.Bytes()))
	if err != nil || len(rows) != 1 || rows["public.users"] != 42 {
		t.Fatalf("rows %v err %v", rows, err)
	}
}

func TestDrillStreamChangedInStorage(t *testing.T) {
	enc, id := encrypted(t, []byte("PGDMP the dump"))
	rt := &runtime.Fake{}
	_, err := drillStream(context.Background(), rt, runtime.ContainerSpec{Cmd: []string{"sh"}}, bytes.NewReader(enc.Bytes()), id, sumOf([]byte("other")))
	if err == nil || !strings.Contains(err.Error(), "changed in storage") {
		t.Fatalf("err %v", err)
	}
	if len(rt.Ran) != 0 {
		t.Fatalf("ran %+v", rt.Ran)
	}
}

func TestDrillStreamFailedRestoreSaysWhy(t *testing.T) {
	enc, id := encrypted(t, []byte("PGDMP the dump"))
	rt := &runtime.Fake{OnRun: func(runtime.ContainerSpec, []byte) (string, int, string, error) {
		return "", 1, "pg_restore: error: could not execute query", nil
	}}
	_, err := drillStream(context.Background(), rt, runtime.ContainerSpec{Cmd: []string{"sh"}}, bytes.NewReader(enc.Bytes()), id, sumOf(enc.Bytes()))
	if err == nil || !strings.Contains(err.Error(), "could not execute query") {
		t.Fatalf("err %v", err)
	}
}
