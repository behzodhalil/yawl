package exec

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/behzodhalil/yawl/internal/agent/backup"
	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
)

const (
	rehearsalLabel        = "yawl.rehearsal"
	rehearsalDeployLabel  = "yawl.rehearsal.deploy"
	rehearsalRestoreLimit = time.Hour
	rehearsalDBMemory     = 512 << 20
	rehearsalDBCPU        = 1
	rehearsalHeadroom     = 256 << 20
	scratchStartLimit     = 2 * time.Minute
	scratchStartPoll      = 200 * time.Millisecond
	lockPoll              = 100 * time.Millisecond
	lockQueryTimeoutMs    = 1000
	lockWatchStartLimit   = 30 * time.Second
	untouched             = " Production was not touched."
)

var (
	errRehearsalTooLong = errors.New("stopped: the rehearsal ran past the release timeout and 1 hour for the restore")
	errRestoreTooLong   = errors.New("stopped: restoring the copies took longer than 1 hour")
)

var rehearsalRestoreScript = "set -e\n" + backup.ReadRoles + `n=0
until pg_isready -q; do
  n=$((n+1))
  if [ "$n" -ge "$WAIT_TRIES" ]; then echo "the copy did not accept connections" >&2; exit 1; fi
  sleep "$WAIT_SECONDS"
done
` + backup.ApplyRolesWith("psql") + `pg_restore -d app --no-owner --no-privileges --exit-on-error
echo '{}'`

const lockWatchScript = `while :; do psql -AtX -c "$LOCK_SQL"; sleep "$POLL_SECONDS"; done`

const lockSQL = `SELECT json_build_object('at', (extract(epoch FROM clock_timestamp()) * 1000)::bigint, 'locks', coalesce(json_agg(json_build_array(n.nspname || '.' || c.relname, l.mode)), '[]'::json)) FROM pg_locks l JOIN pg_class c ON c.oid = l.relation JOIN pg_namespace n ON n.oid = c.relnamespace WHERE l.locktype = 'relation' AND l.granted AND l.pid <> pg_backend_pid() AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND c.relkind IN ('r', 'p', 'm')`

type scratchCopy struct {
	db             proto.RehearseDB
	host, password string
	image          string
}

func (c scratchCopy) clientEnv() []string {
	return []string{"PGHOST=" + c.host, "PGUSER=app", "PGDATABASE=app", "PGPASSWORD=" + c.password}
}

func seconds(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) }

func rehearsalSkipped(why string) proto.Result { return ok(proto.RehearseData{Skipped: why}) }

func (d *Dispatcher) rehearse(ctx context.Context, a proto.RehearseArgs) proto.Result {
	if d.Keys != nil {
		d.Keys.Masker().Add(a.Storage.SecretKey)
	}
	rel := a.Release
	if len(a.Databases) == 0 {
		return rehearsalSkipped("nothing to rehearse: the service refers to no Postgres database")
	}
	ctx, cancel := context.WithTimeoutCause(ctx, rel.Timeout+rehearsalRestoreLimit, errRehearsalTooLong)
	defer cancel()
	id, err := backup.DrillKey(d.DrillDir)
	if err != nil {
		return rehearsalSkipped("drill key: " + err.Error())
	}
	var size uint64
	var names []string
	for _, db := range a.Databases {
		if backup.Fingerprint(id.Recipient()) != db.DrillKey {
			return rehearsalSkipped("key: the backup of " + db.Name + " was made for another drill key (another server, or this agent was set up again)")
		}
		size += uint64(max(db.SizeBytes, 0))
		names = append(names, db.Name)
	}
	copiesOf := strings.Join(names, " and ")
	if avail, need := memAvailable(), uint64(len(a.Databases))*rehearsalDBMemory+uint64(max(rel.MemoryBytes, 0))+rehearsalHeadroom; avail < need {
		return rehearsalSkipped(fmt.Sprintf("memory: %d MB available, a rehearsal needs %d MB", avail>>20, need>>20))
	}
	free, total := freeDisk(drillDiskRoot)
	if total == 0 {
		return rehearsalSkipped("disk: cannot read the free space on " + drillDiskRoot)
	}
	if need := size*12/10 + total*diskReservePercent/100; free < need {
		return rehearsalSkipped(fmt.Sprintf("disk: %d MB free, the copies need about %d MB", free>>20, need>>20))
	}
	if cause := checkCPU(rel.Service, rel.CPUCores, goruntime.NumCPU()); cause != "" {
		return rehearsalSkipped(cause)
	}
	env, cause := d.env(rel.Vars)
	if cause != "" {
		return rehearsalSkipped(cause)
	}
	copies := make([]scratchCopy, len(a.Databases))
	for i, db := range a.Databases {
		_, _, _, image := dbNames("", rel.Project, rel.Env, db.Name, db.Version)
		copies[i] = scratchCopy{db: db, host: db.Name + "-rehearsal", password: rand.Text(), image: image}
	}
	env = rewriteRefs(env, copies)
	if rel.Kind == "web" {
		env = append(env, "PORT="+strconv.Itoa(rel.Port))
	}

	network := "yawl-rehearsal-" + rel.Deploy
	labels := map[string]string{rehearsalLabel: "1", rehearsalDeployLabel: rel.Deploy}
	clean := context.WithoutCancel(ctx)
	if err := d.rt.InternalNetwork(ctx, network, labels); err != nil {
		return rehearsalSkipped("network: " + err.Error())
	}
	defer d.rt.RemoveNetworks(clean, map[string]string{rehearsalDeployLabel: rel.Deploy})
	run, stop := context.WithCancelCause(ctx)
	watching := watchDisk(run, stop)
	defer func() {
		stop(nil)
		<-watching
	}()

	restoring, stopRestore := context.WithTimeoutCause(run, rehearsalRestoreLimit, errRestoreTooLong)
	defer stopRestore()
	started := time.Now()
	for _, c := range copies {
		cid, err := d.rt.Start(restoring, runtime.ContainerSpec{Name: network + "-" + c.db.Name, Image: c.image, Network: network, Aliases: []string{c.host}, Labels: labels,
			Env: []string{"POSTGRES_USER=app", "POSTGRES_DB=app", "POSTGRES_PASSWORD=" + c.password}, Memory: rehearsalDBMemory, CPU: rehearsalDBCPU})
		if cid != "" {
			defer d.rt.Remove(clean, cid)
		}
		if err != nil {
			return rehearsalSkipped(stopped(restoring, "the copy of "+c.db.Name+" did not start: "+err.Error()))
		}
		spec := runtime.ContainerSpec{Image: c.image, Network: network, Labels: labels, Cmd: []string{"sh", "-c", rehearsalRestoreScript},
			Env: append(c.clientEnv(), "WAIT_TRIES="+strconv.Itoa(int(scratchStartLimit/scratchStartPoll)), "WAIT_SECONDS="+seconds(scratchStartPoll))}
		if _, err := backup.DrillPostgres(restoring, d.rt, spec, id, target(a.Storage), c.db.Key, c.db.SHA256, c.db.RolesSHA256); err != nil {
			return rehearsalSkipped(stopped(restoring, "the backup of "+c.db.Name+" did not restore: "+err.Error()))
		}
	}
	restoreMs := time.Since(started).Milliseconds()

	polling, stopPolling := context.WithCancel(run)
	var polls sync.WaitGroup
	defer func() {
		stopPolling()
		polls.Wait()
	}()
	watches := make([]*lockWatch, len(copies))
	var unmeasured []string
	for i, c := range copies {
		w := newLockWatch()
		watches[i] = w
		exited := make(chan string, 1)
		polls.Add(1)
		go func() {
			defer polls.Done()
			_, stderr, err := d.rt.RunOnce(polling, runtime.ContainerSpec{Image: c.image, Network: network, Labels: labels, Cmd: []string{"sh", "-c", lockWatchScript},
				Env: append(c.clientEnv(), "PGOPTIONS=-c statement_timeout="+strconv.Itoa(lockQueryTimeoutMs), "LOCK_SQL="+lockSQL, "POLL_SECONDS="+seconds(lockPoll))}, nil, w)
			if err != nil {
				stderr = strings.TrimSpace(stderr + " " + err.Error())
			}
			exited <- stderr
		}()
		select {
		case <-w.first:
		case stderr := <-exited:
			if !w.ticked {
				unmeasured = append(unmeasured, c.db.Name+": the lock poller stopped: "+lastLine(stderr))
			}
		case <-time.After(lockWatchStartLimit):
			unmeasured = append(unmeasured, fmt.Sprintf("%s: the lock poller did not answer in %s", c.db.Name, lockWatchStartLimit))
		case <-run.Done():
		}
	}
	if run.Err() != nil {
		return rehearsalSkipped(context.Cause(run).Error())
	}

	releasing, stopRelease := context.WithTimeout(run, rel.Timeout)
	defer stopRelease()
	var mounts []runtime.Mount
	for _, v := range rel.Volumes {
		mounts = append(mounts, runtime.Mount{Target: v.Path, Volume: true})
	}
	out := &tail{max: 4 << 10}
	began := time.Now()
	exit, stderr, err := d.rt.RunOnce(releasing, runtime.ContainerSpec{Name: network + "-release", Image: rel.Image, Network: network, Env: env, Cmd: rel.Cmd,
		Mounts: mounts, CPU: rel.CPUCores, Memory: rel.MemoryBytes, Labels: labels}, nil, out)
	releaseMs := time.Since(began).Milliseconds()
	timedOut := errors.Is(err, context.DeadlineExceeded) && run.Err() == nil
	stopPolling()
	polls.Wait()
	output := strings.TrimRight(out.String(), "\n")
	if stderr != "" {
		output = strings.TrimRight(output+"\n"+stderr, "\n")
	}
	switch {
	case run.Err() != nil:
		return rehearsalSkipped(context.Cause(run).Error())
	case timedOut:
		return proto.Result{Output: output, Cause: fmt.Sprintf("Rehearsal: the release did not finish in %s on a copy of %s.%s", rel.Timeout, copiesOf, untouched)}
	case err != nil:
		return rehearsalSkipped("the release container did not run: " + err.Error())
	case exit != 0:
		return releaseFailed(rel.Service, copiesOf, exit, output)
	}
	data := proto.RehearseData{RestoreMs: restoreMs, ReleaseMs: releaseMs, Unmeasured: strings.Join(unmeasured, "; ")}
	for i, w := range watches {
		w.end()
		data.Locks = append(data.Locks, w.locks(copies[i].db.Name)...)
	}
	return ok(data)
}

func stopped(ctx context.Context, cause string) string {
	if ctx.Err() != nil {
		return context.Cause(ctx).Error()
	}
	return cause
}

func rewriteRefs(env []string, copies []scratchCopy) []string {
	to := map[string]string{}
	for _, c := range copies {
		for _, k := range c.db.Vars {
			to[k] = dbURL("", c.host, c.password)
		}
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if url, ok := to[k]; ok {
			kv = k + "=" + url
		}
		out = append(out, kv)
	}
	return out
}

func releaseFailed(service, copiesOf string, exit int, output string) proto.Result {
	last := lastLine(output)
	cause := fmt.Sprintf("Rehearsal: the release exited with code %d on a copy of %s: %s.", exit, copiesOf, strings.TrimSuffix(last, "."))
	if line := networkLine(output); line != "" {
		quoted := ""
		if line != last {
			quoted = " (" + line + ")"
		}
		cause += fmt.Sprintf(" It tried to reach the network%s: on a copy it reaches only %s, no internet and no other service. If the release needs them, switch rehearsal off for %s (rehearse: false).", quoted, copiesOf, service)
	}
	return proto.Result{Output: output, Cause: cause + untouched}
}

func (d *Dispatcher) SweepRehearsals(ctx context.Context) {
	only := map[string]string{rehearsalLabel: "1"}
	leftovers, err := d.rt.List(ctx, only)
	if err != nil {
		slog.Warn("rehearsal sweep", "err", err)
	}
	for _, c := range leftovers {
		if err := d.rt.Remove(ctx, c.ID); err != nil {
			slog.Warn("rehearsal sweep", "container", c.ID, "err", err)
		}
	}
	if err := d.rt.RemoveNetworks(ctx, only); err != nil {
		slog.Warn("rehearsal sweep", "err", err)
	}
}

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
