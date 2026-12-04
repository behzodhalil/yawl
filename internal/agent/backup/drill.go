package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"filippo.io/age"
	"github.com/minio/minio-go/v7"

	"github.com/behzodhalil/yawl/internal/agent/runtime"
)

func Drill(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, id *age.X25519Identity, t Target, key, sum string) (map[string]int64, error) {
	c, err := t.client()
	if err != nil {
		return nil, err
	}
	obj, err := c.GetObject(ctx, t.Bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", key, err)
	}
	defer obj.Close()
	rows, err := drillStream(ctx, rt, spec, obj, id, sum)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return rows, nil
}

func drillStream(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, r io.Reader, id *age.X25519Identity, sum string) (map[string]int64, error) {
	var out bytes.Buffer
	if err := restoreStreamTo(ctx, rt, spec, r, id, sum, &out, drillWording); err != nil {
		return nil, err
	}
	var rows map[string]int64
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &rows); err != nil {
		return nil, fmt.Errorf("the row counts did not parse: %w", err)
	}
	return rows, nil
}
