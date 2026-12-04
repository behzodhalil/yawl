package deploy

import (
	"slices"
	"testing"

	"github.com/behzodhalil/yawl/internal/spec"
)

func TestRehearseStep(t *testing.T) {
	pg := Opts{Release: true, Snapshot: true, Postgres: true}
	with := func(f func(*Opts)) Opts {
		o := pg
		f(&o)
		return o
	}
	web := []Step{StepBuild, StepRehearse, StepSnapshot, StepRelease, StepStart, StepCheck, StepSwitch, StepDrain}
	plain := []Step{StepBuild, StepSnapshot, StepRelease, StepStart, StepCheck, StepSwitch, StepDrain}
	rollback := []Step{StepStart, StepCheck, StepSwitch, StepDrain}
	for name, c := range map[string]struct {
		kind spec.Kind
		o    Opts
		want []Step
	}{
		"web with a Postgres reference": {spec.KindWeb, pg, web},
		"image":                         {spec.KindWeb, with(func(o *Opts) { o.Pull = true }), append([]Step{StepPull}, web[1:]...)},
		"worker":                        {spec.KindWorker, pg, []Step{StepBuild, StepRehearse, StepSnapshot, StepRelease, StepStopOld, StepStart, StepCheck}},
		"volumes rehearse before stop":  {spec.KindWeb, with(func(o *Opts) { o.Volumes = true }), []Step{StepBuild, StepRehearse, StepSnapshot, StepStopOld, StepRelease, StepStart, StepCheck, StepSwitch}},
		"worker with volumes":           {spec.KindWorker, with(func(o *Opts) { o.Volumes = true }), []Step{StepBuild, StepRehearse, StepSnapshot, StepStopOld, StepRelease, StepStart, StepCheck}},
		"switched off":                  {spec.KindWeb, with(func(o *Opts) { o.RehearseOff = true }), plain},
		"no Postgres reference":         {spec.KindWeb, Opts{Release: true}, []Step{StepBuild, StepRelease, StepStart, StepCheck, StepSwitch, StepDrain}},
		"no release":                    {spec.KindWeb, Opts{Postgres: true}, []Step{StepBuild, StepStart, StepCheck, StepSwitch, StepDrain}},
		"no release, asked":             {spec.KindWeb, Opts{Postgres: true, Rehearse: true}, []Step{StepBuild, StepStart, StepCheck, StepSwitch, StepDrain}},
		"asked beats the switch":        {spec.KindWeb, with(func(o *Opts) { o.RehearseOff, o.Rehearse = true, true }), web},
		"asked without Postgres":        {spec.KindWeb, Opts{Release: true, Rehearse: true}, []Step{StepBuild, StepRehearse, StepRelease, StepStart, StepCheck, StepSwitch, StepDrain}},
		"preview":                       {spec.KindWeb, with(func(o *Opts) { o.Preview = true }), plain},
		"preview, asked":                {spec.KindWeb, with(func(o *Opts) { o.Preview, o.Rehearse = true, true }), plain},
		"rollback":                      {spec.KindWeb, with(func(o *Opts) { o.Rollback = true }), rollback},
		"rollback, asked":               {spec.KindWeb, with(func(o *Opts) { o.Rollback, o.Rehearse = true, true }), rollback},
	} {
		if got := StepsFor(c.kind, c.o); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestRehearseFailureKeepsTheLiveVersion(t *testing.T) {
	if After(StepRehearse) != Rehearsing {
		t.Fatal(After(StepRehearse))
	}
	for _, k := range []spec.Kind{spec.KindWeb, spec.KindWorker} {
		for _, o := range []Opts{{Release: true, Postgres: true}, {Release: true, Postgres: true, Volumes: true}} {
			if got := OnFailWith(k, o, StepRehearse); got != Failed {
				t.Fatalf("%s %+v: %s", k, o, got)
			}
		}
	}
}
