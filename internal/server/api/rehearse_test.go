package api

import (
	"testing"

	"github.com/behzodhalil/yawl/internal/spec"
)

func TestFormCarriesTheRehearseSwitch(t *testing.T) {
	off := false
	f := formOf(spec.Service{Name: "api", Kind: spec.KindWeb, Rehearse: &off})
	if !f.NoRehearse {
		t.Fatal("the form shows rehearsal on")
	}
	s, err := f.spec()
	if err != nil || s.RehearseOn() {
		t.Fatalf("%v %v", s.Rehearse, err)
	}
	f.NoRehearse = false
	if s, _ := f.spec(); s.Rehearse != nil {
		t.Fatal("rehearsal on must leave the spec unset")
	}
}
