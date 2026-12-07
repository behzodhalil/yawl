package cloud

import (
	"context"
	"log/slog"
	"strings"
	"time"
)

const (
	tickEvery   = 5 * time.Minute
	silentAfter = time.Hour
)

func (f *front) tick(ctx context.Context, now time.Time) {
	f.logSilentCells(now)
}

func (f *front) logSilentCells(now time.Time) {
	rows, err := f.st.db.Query(`SELECT name FROM cells WHERE made = 1 AND COALESCE(NULLIF(seen_at, 0), created_at) < ? ORDER BY name`, now.Add(-silentAfter).UnixMilli())
	if err != nil {
		slog.Error("cloud: look for silent cells", "err", err)
		return
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			names = append(names, n)
		}
	}
	if len(names) > 0 {
		slog.Error("cloud: cells have not asked for billing in an hour", "cells", strings.Join(names, ","))
	}
}

func runTick(ctx context.Context, tick func(context.Context, time.Time)) {
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			tick(ctx, now)
		}
	}
}
