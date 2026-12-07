package exec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"filippo.io/age"

	"github.com/behzodhalil/yawl/internal/agent/backup"
	"github.com/behzodhalil/yawl/internal/agent/metrics"
	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
)

const (
	exactCountBelowRows = 10000
	countRows           = "(xpath('/row/c/text()', query_to_xml(format('SELECT count(*) AS c FROM %I.%I', n.nspname, c.relname), false, true, '')))[1]::text::bigint"
	userTables          = "FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind = 'r' AND c.relpersistence <> 't' AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg_toast%'"
	countSQL            = "SELECT coalesce(json_object_agg(n.nspname || '.' || c.relname, " + countRows + "), '{}'::json) " + userTables
)

var baselineSQL = "SELECT json_build_object('size', pg_database_size(current_database()), 'tables', coalesce((SELECT json_object_agg(n.nspname || '.' || c.relname, " +
	"CASE WHEN c.reltuples BETWEEN 0 AND " + strconv.Itoa(exactCountBelowRows-1) + " THEN " + countRows + " ELSE c.reltuples::bigint END) " + userTables + "), '{}'::json))"

var drillScript = "set -e\n" + backup.ReadRoles + `mkdir -p "$PGDATA"
chown postgres "$PGDATA"
gosu postgres initdb -D "$PGDATA" -U app --auth=trust >/dev/null
gosu postgres pg_ctl -D "$PGDATA" -o "-c listen_addresses=''" -w start >/dev/null
gosu postgres createdb -U app app
` + backup.ApplyRolesWith("gosu postgres psql -U app -d app") + `gosu postgres pg_restore -U app -d app --no-owner --no-privileges --exit-on-error
gosu postgres psql -U app -d app -AtX -c "$COUNT_SQL"`

const (
	baselineTimeout    = 5 * time.Minute
	drillDeadline      = 2 * time.Hour
	drillLabel         = "yawl.drill"
	drillMemory        = 512 << 20
	drillCPU           = 1
	drillHeadroom      = 256 << 20
	diskReservePercent = 15
	diskFloorPercent   = 10
)

var (
	drillDiskRoot = "/var/lib/docker"
	diskPoll      = 10 * time.Second
	freeDisk      = func(dir string) (free, total uint64) {
		var s syscall.Statfs_t
		if syscall.Statfs(dir, &s) != nil {
			return 0, 0
		}
		return s.Bavail * uint64(s.Bsize), s.Blocks * uint64(s.Bsize)
	}
	memAvailable = func() uint64 {
		b, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			return 0
		}
		used, total := metrics.ParseMeminfo(string(b))
		return total - used
	}
	errDrillTooLong = errors.New("stopped: the drill ran past 2 hours")
	errDiskLow      = errors.New("stopped: disk below 10 % free")
	errDiskUnread   = errors.New("stopped: disk space could not be read")
)

func (d *Dispatcher) drillExtras(ctx context.Context, baseline runtime.ContainerSpec, host string) ([]age.Recipient, string, *proto.DBStats) {
	extra, fingerprint := d.drillRecipient()
	if extra == nil {
		return nil, "", nil
	}
	return extra, fingerprint, d.baseline(ctx, baseline, host)
}

func (d *Dispatcher) drillRecipient() ([]age.Recipient, string) {
	id, err := backup.DrillKey(d.DrillDir)
	if err != nil {
		slog.Warn("drill key", "dir", d.DrillDir, "err", err)
		return nil, ""
	}
	return []age.Recipient{id.Recipient()}, backup.Fingerprint(id.Recipient())
}

func postgresBaseline(db backup.DB) runtime.ContainerSpec {
	return runtime.ContainerSpec{Image: db.Image, Network: db.Network, Env: []string{"PGPASSWORD=" + db.Password, "PGOPTIONS=-c statement_timeout=290s -c lock_timeout=5s"},
		Cmd: []string{"psql", "-h", db.Host, "-U", "app", "-d", "app", "-AtX", "-c", baselineSQL}}
}

func (d *Dispatcher) baseline(ctx context.Context, spec runtime.ContainerSpec, host string) *proto.DBStats {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), baselineTimeout)
	defer cancel()
	var out bytes.Buffer
	exit, stderr, err := d.rt.RunOnce(ctx, spec, nil, &out)
	if err != nil || exit != 0 {
		slog.Warn("drill baseline not read", "db", host, "exit", exit, "err", err, "stderr", strings.TrimSpace(stderr))
		return nil
	}
	var stats proto.DBStats
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &stats); err != nil {
		slog.Warn("drill baseline not read", "db", host, "err", err)
		return nil
	}
	return &stats
}

func drillSpec(image string) runtime.ContainerSpec {
	return scratch(image, drillMemory, []string{"POSTGRES_USER=app", "POSTGRES_DB=app", "COUNT_SQL=" + countSQL}, []string{"sh", "-c", drillScript})
}

func skipped(why string) proto.Result {
	return ok(proto.DrillData{Skipped: why})
}

func (d *Dispatcher) drill(ctx context.Context, a proto.DrillArgs) proto.Result {
	if d.Keys != nil {
		d.Keys.Masker().Add(a.Storage.SecretKey)
	}
	ctx, cancel := context.WithTimeoutCause(ctx, drillDeadline, errDrillTooLong)
	defer cancel()
	id, err := backup.DrillKey(d.DrillDir)
	if err != nil {
		return proto.Result{Cause: err.Error()}
	}
	if backup.Fingerprint(id.Recipient()) != a.DrillKey {
		return skipped("key: this backup was made for another drill key (another server, or this agent was set up again)")
	}
	spec, known := drillSpecFor(a)
	if !known {
		return skipped("kind: this agent has no restore drill for " + a.Kind + "; update it")
	}
	if why := roomForDrill(spec.Memory, a.DBSizeBytes); why != "" {
		return skipped(why)
	}
	var rows map[string]int64
	restoreMs, err := whileDiskHolds(ctx, func(run context.Context) (err error) {
		switch {
		case a.Volume != "":
			rows, err = backup.DrillTar(run, d.rt, spec, id, target(a.Storage), a.Key, a.SHA256)
		case isPostgres(a.Kind):
			rows, err = backup.DrillPostgres(run, d.rt, spec, id, target(a.Storage), a.Key, a.SHA256, a.RolesSHA256)
		default:
			rows, err = backup.Drill(run, d.rt, spec, id, target(a.Storage), a.Key, a.SHA256)
		}
		return err
	})
	if err != nil {
		return proto.Result{Cause: err.Error()}
	}
	return ok(proto.DrillData{RestoreMs: restoreMs, Rows: rows})
}

func roomForDrill(memory, sizeBytes int64) string {
	if avail, need := memAvailable(), uint64(memory)+drillHeadroom; avail < need {
		return fmt.Sprintf("memory: %d MB available, a drill needs %d MB", avail>>20, need>>20)
	}
	free, total := freeDisk(drillDiskRoot)
	if total == 0 {
		return "disk: cannot read the free space on " + drillDiskRoot
	}
	if need := uint64(max(sizeBytes, 0))*12/10 + total*diskReservePercent/100; free < need {
		return fmt.Sprintf("disk: %d MB free, the copy needs about %d MB", free>>20, need>>20)
	}
	return ""
}

func whileDiskHolds(ctx context.Context, f func(context.Context) error) (int64, error) {
	run, stop := context.WithCancelCause(ctx)
	watching := watchDisk(run, stop)
	started := time.Now()
	err := f(run)
	restoreMs := time.Since(started).Milliseconds()
	stopped := run.Err() != nil
	stop(nil)
	<-watching
	if err != nil && stopped {
		return restoreMs, context.Cause(run)
	}
	return restoreMs, err
}

func watchDisk(ctx context.Context, stop context.CancelCauseFunc) <-chan struct{} {
	done := make(chan struct{})
	every := diskPoll
	go func() {
		defer close(done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				free, total := freeDisk(drillDiskRoot)
				if total == 0 {
					stop(errDiskUnread)
					return
				}
				if free < total*diskFloorPercent/100 {
					stop(errDiskLow)
					return
				}
			}
		}
	}()
	return done
}

func (d *Dispatcher) SweepDrills(ctx context.Context) {
	leftovers, err := d.rt.List(ctx, map[string]string{drillLabel: "1"})
	if err != nil {
		slog.Warn("drill sweep", "err", err)
		return
	}
	for _, c := range leftovers {
		if err := d.rt.Remove(ctx, c.ID); err != nil {
			slog.Warn("drill sweep", "container", c.ID, "err", err)
		}
	}
}
