package spec

import (
	"strings"
	"testing"
)

func TestRehearseDefaultsOnAndMarshalsOnlyWhenOff(t *testing.T) {
	f, err := Parse([]byte("project: acme\nenvironment: production\nserver: hel1\nservices:\n  - {name: api, kind: web, repo: \"https://x/api\"}\n  - {name: jobs, kind: worker, repo: \"https://x/jobs\", rehearse: false}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !f.Services[0].RehearseOn() || f.Services[1].RehearseOn() {
		t.Fatalf("%v %v", f.Services[0].Rehearse, f.Services[1].Rehearse)
	}
	b, err := Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), "rehearse") != 1 || !strings.Contains(string(b), "rehearse: false") {
		t.Fatalf("%s", b)
	}
}
