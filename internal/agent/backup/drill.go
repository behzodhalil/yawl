package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"filippo.io/age"
	"github.com/minio/minio-go/v7"

	"github.com/behzodhalil/yawl/internal/agent/runtime"
)

func Drill(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, id *age.X25519Identity, t Target, key, sum string) (map[string]int64, error) {
	return drillFrom(ctx, rt, spec, id, t, key, sum, drillStream(nil))
}

func DrillPostgres(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, id *age.X25519Identity, t Target, key, sum, rolesSum string) (map[string]int64, error) {
	script, err := rolesFrom(ctx, t, key, rolesSum, id, drillWording)
	if err != nil {
		return nil, err
	}
	return drillFrom(ctx, rt, spec, id, t, key, sum, drillStream(rolesHead(script)))
}

func DrillTar(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, id *age.X25519Identity, t Target, key, sum string) (map[string]int64, error) {
	return drillFrom(ctx, rt, spec, id, t, key, sum, drillTarStream)
}

type drillRun func(context.Context, runtime.Runtime, runtime.ContainerSpec, io.Reader, *age.X25519Identity, string) (map[string]int64, error)

func drillFrom(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, id *age.X25519Identity, t Target, key, sum string, stream drillRun) (map[string]int64, error) {
	c, err := t.client()
	if err != nil {
		return nil, err
	}
	obj, err := c.GetObject(ctx, t.Bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", key, err)
	}
	defer obj.Close()
	rows, err := stream(ctx, rt, spec, obj, id, sum)
	if errors.Is(err, errRolesApply) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return rows, nil
}

func drillTarStream(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, r io.Reader, id *age.X25519Identity, sum string) (map[string]int64, error) {
	c := countTar()
	err := restoreStreamTo(ctx, rt, spec, r, id, sum, nil, nil, c, drillWording)
	n := c.Close()
	if err != nil {
		return nil, err
	}
	if n == nil {
		return nil, errors.New("the backup is not a whole tar")
	}
	return n.Rows(), nil
}

func drillStream(head []byte) drillRun {
	return func(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, r io.Reader, id *age.X25519Identity, sum string) (map[string]int64, error) {
		var out bytes.Buffer
		if err := restoreStreamTo(ctx, rt, spec, r, id, sum, head, &out, nil, drillWording); err != nil {
			return nil, err
		}
		var rows map[string]int64
		if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &rows); err != nil {
			return nil, fmt.Errorf("the row counts did not parse: %w", err)
		}
		return rows, nil
	}
}
