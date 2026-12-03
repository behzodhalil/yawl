package app

import (
	"context"

	"github.com/behzodhalil/yawl/internal/server/store/db"
)

func DrillsOn(ctx context.Context, q *db.Queries) bool {
	v, err := q.GetSetting(ctx, "drill.enabled")
	return err != nil || v != "0"
}
