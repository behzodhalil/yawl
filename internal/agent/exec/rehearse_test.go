package exec

import (
	"fmt"
	"slices"
	"testing"

	"github.com/behzodhalil/yawl/internal/proto"
)

func TestLockWatchKeepsLongestRunAndStrongestMode(t *testing.T) {
	w := newLockWatch()
	users := [][2]string{{"public.users", "ShareLock"}}
	for at := int64(0); at <= 1500; at += 100 {
		held := users
		if at == 700 {
			held = [][2]string{{"public.users", "AccessExclusiveLock"}, {"public.users", "RowExclusiveLock"}}
		}
		w.tick(at, held)
	}
	w.tick(1600, nil)
	w.tick(1700, [][2]string{{"public.orders", "ExclusiveLock"}})
	w.tick(1900, nil)
	w.tick(2000, [][2]string{{"public.orders", "ExclusiveLock"}, {"public.audit", "RowExclusiveLock"}})
	w.end()
	got := w.locks("acme-db")
	want := []proto.TableLock{
		{Database: "acme-db", Table: "public.users", Mode: "AccessExclusiveLock", HeldMs: 1600},
		{Database: "acme-db", Table: "public.orders", Mode: "ExclusiveLock", HeldMs: 200},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("locks %+v\nwant  %+v", got, want)
	}
}

func TestLockWatchReadsPollerLines(t *testing.T) {
	w := newLockWatch()
	fmt.Fprintf(w, "%s\n", `{"at": 1000, "locks": [["public.t", "AccessExclusiveLock"]]}`)
	select {
	case <-w.first:
	default:
		t.Fatal("the first tick was not signalled")
	}
	fmt.Fprint(w, `{"at": 2200, "locks": [["public.t", "AccessExclusiveLock"]]}`+"\n"+`psql: warning`+"\n"+`{"at": 2300, `)
	fmt.Fprint(w, `"locks": []}`+"\n")
	w.end()
	if got := w.locks("db"); len(got) != 1 || got[0].HeldMs != 1300 || got[0].Table != "public.t" {
		t.Fatalf("%+v", got)
	}
}

func TestNetworkLine(t *testing.T) {
	for out, want := range map[string]string{
		"Running migrations\npsql: error: could not translate host name \"api.stripe.com\" to address: Name or service not known\n": `psql: error: could not translate host name "api.stripe.com" to address: Name or service not known`,
		"Error: getaddrinfo ENOTFOUND hooks.slack.com":                      "Error: getaddrinfo ENOTFOUND hooks.slack.com",
		"wget: bad address 'example.com'":                                   "wget: bad address 'example.com'",
		"dial tcp 10.0.0.9:6379: connect: network is unreachable":           "dial tcp 10.0.0.9:6379: connect: network is unreachable",
		"ERROR:  relation \"missing\" does not exist":                       "",
		"curl: (6) Could not resolve host: example.com\nexit 6":             "curl: (6) Could not resolve host: example.com",
		"socket.gaierror: [Errno -3] Temporary failure in name resolution":  "socket.gaierror: [Errno -3] Temporary failure in name resolution",
		"redis: dial tcp: lookup acme-cache on 127.0.0.11:53: no such host": "redis: dial tcp: lookup acme-cache on 127.0.0.11:53: no such host",
	} {
		if got := networkLine(out); got != want {
			t.Errorf("networkLine(%q) = %q, want %q", out, got, want)
		}
	}
}
