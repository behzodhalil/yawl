package exec

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/behzodhalil/yawl/internal/agent/backup"
	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
	"github.com/behzodhalil/yawl/internal/seal"
)

func target(s proto.Storage) backup.Target {
	return backup.Target{Endpoint: s.Endpoint, Bucket: s.Bucket, Region: s.Region, AccessKey: s.AccessKey, SecretKey: s.SecretKey, Insecure: s.Insecure}
}

func (d *Dispatcher) backup(ctx context.Context, a proto.BackupArgs) proto.Result {
	if d.Keys != nil {
		d.Keys.Masker().Add(a.Storage.SecretKey)
	}
	pw, cause := d.open(proto.SealedVar{Key: "PASSWORD", Box: a.Password})
	if cause != "" {
		return proto.Result{Cause: cause}
	}
	rec, err := seal.ParsePublicKey(a.RecoveryPubkey)
	if err != nil {
		return proto.Result{Cause: "bad recovery key: " + err.Error()}
	}
	_, volume, network, image := dbNames(a.Kind, a.Project, a.Env, a.Name, a.Version)
	var size int64
	var sum string
	var drillKey, rolesSum string
	var stats *proto.DBStats
	if a.Base && isPostgres(a.Kind) {
		// -X none: fetching the WAL fails once a busy database recycles it mid backup
		spec := runtime.ContainerSpec{Image: image, Network: network, Env: []string{"PGPASSWORD=" + string(pw)},
			Cmd: []string{"pg_basebackup", "-h", a.Name, "-U", "app", "-D", "-", "-Ft", "-X", "none"}}
		size, sum, err = backup.DumpSpec(ctx, d.rt, spec, rec, target(a.Storage), a.Key)
	} else if e, found := engines[a.Kind]; found && e.dump != nil {
		var extra []age.Recipient
		if r := drillRecipes[a.Kind]; a.Drill && r.baseline != nil {
			extra, drillKey, stats = d.drillExtras(ctx, clientSpec(e, image, network, a.Name, string(pw), r.baseline(a.Name)), a.Name)
		}
		size, sum, err = backup.DumpSpec(ctx, d.rt, clientSpec(e, image, network, a.Name, string(pw), e.dump(a.Name)), rec, target(a.Storage), a.Key, extra...)
	} else if isPostgres(a.Kind) {
		db := backup.DB{Image: image, Network: network, Host: a.Name, Password: string(pw)}
		var extra []age.Recipient
		if a.Drill {
			extra, drillKey, stats = d.drillExtras(ctx, postgresBaseline(db), a.Name)
		}
		size, sum, err = backup.Dump(ctx, d.rt, db, rec, target(a.Storage), a.Key, extra...)
		if err == nil {
			var rolesErr error
			if rolesSum, rolesErr = backup.DumpRoles(ctx, d.rt, db, rec, target(a.Storage), a.Key, extra...); rolesErr != nil {
				slog.Warn("roles not backed up", "db", a.Name, "err", rolesErr)
			}
		}
	} else {
		var extra []age.Recipient
		if a.Drill {
			extra, drillKey, stats = d.drillExtras(ctx, valkeyBaseline(image, network, a.Name, string(pw)), a.Name)
		}
		resume, cause := d.pauseRewrites(ctx, image, network, a.Name, string(pw))
		if cause != "" {
			return proto.Result{Cause: cause}
		}
		var count *backup.TarCount
		size, sum, count, err = backup.DumpVolumeCounted(ctx, d.rt, volume, rec, target(a.Storage), a.Key, extra...)
		resume()
		if stats != nil {
			stats.SizeBytes = size
			if count != nil {
				stats.SizeBytes = count.Bytes
			}
		}
	}
	if err != nil {
		return proto.Result{Cause: err.Error()}
	}
	return ok(proto.BackupData{Size: size, SHA256: sum, DrillKey: drillKey, Stats: stats, RolesSHA256: rolesSum})
}

func (d *Dispatcher) copyBackup(ctx context.Context, a proto.CopyBackupArgs) proto.Result {
	if d.Keys != nil {
		d.Keys.Masker().Add(a.From.SecretKey)
		d.Keys.Masker().Add(a.To.SecretKey)
	}
	n, err := backup.Copy(ctx, target(a.From), target(a.To), a.Key)
	if err != nil {
		return proto.Result{Cause: err.Error()}
	}
	return proto.Result{OK: true, Output: fmt.Sprintf("Copied %d bytes to %s.", n, a.To.Bucket)}
}

func (d *Dispatcher) deleteBackups(ctx context.Context, a proto.DeleteBackupsArgs) proto.Result {
	if d.Keys != nil {
		d.Keys.Masker().Add(a.Storage.SecretKey)
	}
	gone, err := backup.Delete(ctx, target(a.Storage), a.Keys)
	res := ok(proto.DeleteBackupsData{Deleted: gone})
	if err != nil {
		res.Output = err.Error()
	}
	return res
}

// Valkey drops a tail cut mid command at load (aof-load-truncated) and ignores dump.rdb while the append only file is on
func (d *Dispatcher) pauseRewrites(ctx context.Context, image, network, host, pw string) (resume func(), cause string) {
	cli := func(args ...string) (string, string) {
		var out bytes.Buffer
		spec := clientSpec(engines["valkey"], image, network, host, pw, append([]string{"valkey-cli", "-h", host}, args...))
		exit, stderr, err := d.rt.RunOnce(context.WithoutCancel(ctx), spec, nil, &out)
		if err != nil {
			return "", err.Error()
		}
		if exit != 0 {
			return "", "valkey-cli exited " + strconv.Itoa(exit) + ": " + stderr
		}
		return out.String(), ""
	}
	was := "100"
	if out, c := cli("CONFIG", "GET", "auto-aof-rewrite-percentage"); c == "" {
		if f := strings.Fields(out); len(f) == 2 {
			was = f[1]
		}
	}
	if _, c := cli("CONFIG", "SET", "auto-aof-rewrite-percentage", "0"); c != "" {
		return nil, c
	}
	resume = func() { cli("CONFIG", "SET", "auto-aof-rewrite-percentage", was) }
	deadline := time.Now().Add(30 * time.Minute)
	for {
		info, c := cli("INFO", "persistence")
		if c != "" {
			resume()
			return nil, c
		}
		if strings.Contains(info, "aof_rewrite_in_progress:0") && strings.Contains(info, "aof_rewrite_scheduled:0") {
			return resume, ""
		}
		if time.Now().After(deadline) {
			resume()
			return nil, host + ": a rewrite of its append only file did not end in 30 minutes"
		}
		select {
		case <-ctx.Done():
			resume()
			return nil, ctx.Err().Error()
		case <-time.After(time.Second):
		}
	}
}

func clientSpec(e engine, image, network, host, pw string, cmd []string) runtime.ContainerSpec {
	s := runtime.ContainerSpec{Image: image, Network: network, Cmd: cmd}
	if e.clientEnv != nil {
		s.Env = e.clientEnv(host, pw)
	}
	return s
}
