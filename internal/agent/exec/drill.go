package exec

import (
	"bytes"
	"context"
	"encoding/json"

	"filippo.io/age"

	"github.com/behzodhalil/yawl/internal/agent/backup"
	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
)

const baselineSQL = `SELECT json_build_object('size', pg_database_size(current_database()), 'tables', coalesce((SELECT json_object_agg(n.nspname || '.' || c.relname, c.reltuples::bigint) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind = 'r' AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg_toast%'), '{}'::json))`

func (d *Dispatcher) drillExtras(ctx context.Context, db backup.DB) ([]age.Recipient, string, *proto.DBStats, error) {
	id, err := backup.DrillKey(d.DrillDir)
	if err != nil {
		return nil, "", nil, err
	}
	return []age.Recipient{id.Recipient()}, backup.Fingerprint(id.Recipient()), d.baseline(ctx, db), nil
}

func (d *Dispatcher) baseline(ctx context.Context, db backup.DB) *proto.DBStats {
	spec := runtime.ContainerSpec{Image: db.Image, Network: db.Network, Env: []string{"PGPASSWORD=" + db.Password},
		Cmd: []string{"psql", "-h", db.Host, "-U", "app", "-d", "app", "-AtX", "-c", baselineSQL}}
	var out bytes.Buffer
	exit, _, err := d.rt.RunOnce(context.WithoutCancel(ctx), spec, nil, &out)
	if err != nil || exit != 0 {
		return nil
	}
	var stats proto.DBStats
	if json.Unmarshal(bytes.TrimSpace(out.Bytes()), &stats) != nil {
		return nil
	}
	return &stats
}
