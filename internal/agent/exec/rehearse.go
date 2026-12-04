package exec

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/behzodhalil/yawl/internal/proto"
)

var lockStrength = map[string]int{"ShareLock": 1, "ShareRowExclusiveLock": 2, "ExclusiveLock": 3, "AccessExclusiveLock": 4}

type lockSample struct {
	At    int64       `json:"at"`
	Locks [][2]string `json:"locks"`
}

type lockWatch struct {
	pending   []byte
	first     chan struct{}
	ticked    bool
	lastAt    int64
	since     map[string]int64
	strongest map[string]string
	longest   map[string]int64
}

func newLockWatch() *lockWatch {
	return &lockWatch{first: make(chan struct{}), since: map[string]int64{}, strongest: map[string]string{}, longest: map[string]int64{}}
}

func (w *lockWatch) Write(p []byte) (int, error) {
	w.pending = append(w.pending, p...)
	for {
		line, rest, found := bytes.Cut(w.pending, []byte("\n"))
		if !found {
			return len(p), nil
		}
		w.pending = rest
		var s lockSample
		if json.Unmarshal(bytes.TrimSpace(line), &s) != nil || s.At == 0 {
			continue
		}
		w.tick(s.At, s.Locks)
		if !w.ticked {
			w.ticked = true
			close(w.first)
		}
	}
}

func (w *lockWatch) tick(atMs int64, held [][2]string) {
	now := map[string]string{}
	for _, h := range held {
		if lockStrength[h[1]] > lockStrength[now[h[0]]] {
			now[h[0]] = h[1]
		}
	}
	for table, mode := range now {
		if _, open := w.since[table]; !open {
			w.since[table] = atMs
		}
		if lockStrength[mode] > lockStrength[w.strongest[table]] {
			w.strongest[table] = mode
		}
	}
	for table, from := range w.since {
		if _, still := now[table]; !still {
			w.longest[table] = max(w.longest[table], atMs-from)
			delete(w.since, table)
		}
	}
	w.lastAt = atMs
}

func (w *lockWatch) end() {
	for table, from := range w.since {
		w.longest[table] = max(w.longest[table], w.lastAt-from)
	}
	clear(w.since)
}

func (w *lockWatch) locks(database string) []proto.TableLock {
	var out []proto.TableLock
	for table, mode := range w.strongest {
		out = append(out, proto.TableLock{Database: database, Table: table, Mode: mode, HeldMs: w.longest[table]})
	}
	slices.SortFunc(out, func(a, b proto.TableLock) int {
		return cmp.Or(cmp.Compare(b.HeldMs, a.HeldMs), cmp.Compare(a.Table, b.Table))
	})
	return out
}

var networkSigns = []string{"could not resolve", "could not translate host name", "name or service not known", "temporary failure in name resolution",
	"no such host", "getaddrinfo", "enotfound", "eai_again", "network is unreachable", "enetunreach", "no route to host", "ehostunreach", "bad address", "nodename nor servname"}

func networkLine(output string) string {
	for _, l := range strings.Split(output, "\n") {
		low := strings.ToLower(l)
		for _, sign := range networkSigns {
			if strings.Contains(low, sign) {
				return strings.TrimSpace(l)
			}
		}
	}
	return ""
}
