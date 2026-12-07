package cloud

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

const (
	tickEvery   = 5 * time.Minute
	silentAfter = time.Hour
)

const (
	warnFirstAfter  = 16 * 24 * time.Hour
	warnLastAfter   = 27 * 24 * time.Hour
	deleteAfter     = 30 * 24 * time.Hour
	lastWarningLead = deleteAfter - warnLastAfter
	warningsApart   = warnLastAfter - warnFirstAfter

	firstDeletionWarning = "delete-14d"
	lastDeletionWarning  = "delete-3d"
)

func (f *front) tick(ctx context.Context, now time.Time) {
	jobs := []struct {
		name string
		run  func() error
	}{
		{"logSilentCells", func() error { return f.logSilentCells(now) }},
		{"syncAddons", func() error { return f.syncAddons(ctx, now) }},
		{"trialMail", func() error { return f.trialMail(ctx, now) }},
		{"cleanup", func() error { return f.cleanup(ctx, now) }},
	}
	for _, j := range jobs {
		if err := j.run(); err != nil {
			slog.Error("cloud: a tick job failed", "job", j.name, "err", err)
		}
	}
}

func (f *front) logSilentCells(now time.Time) error {
	rows, err := f.st.db.Query(`SELECT name FROM cells WHERE made = 1 AND COALESCE(NULLIF(seen_at, 0), created_at) < ? ORDER BY name`, now.Add(-silentAfter).UnixMilli())
	if err != nil {
		return err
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
	return rows.Err()
}

func (f *front) cleanup(ctx context.Context, now time.Time) error {
	if f.cfg.Mail == nil || !f.billingOn() {
		return nil
	}
	panels, err := f.st.neverPaidPanels()
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range panels {
		ends := time.UnixMilli(p.TrialEndsMs)
		first := f.st.mailedAt(p.Cell.Account, firstDeletionWarning)
		if first < ends.Add(warnFirstAfter).UnixMilli() {
			first = 0
		}
		last := f.st.mailedAt(p.Cell.Account, lastDeletionWarning)
		if first == 0 || last < ends.Add(warnLastAfter).UnixMilli() || last < first+warningsApart.Milliseconds() {
			last = 0
		}
		switch {
		case first == 0 && !now.Before(ends.Add(warnFirstAfter)):
			errs = append(errs, f.warnDeletion(ctx, p, firstDeletionWarning, "14 days", now))
		case first != 0 && last == 0 && !now.Before(ends.Add(warnLastAfter)) && !now.Before(time.UnixMilli(first).Add(warningsApart)):
			errs = append(errs, f.warnDeletion(ctx, p, lastDeletionWarning, "3 days", now))
		case last != 0 && !now.Before(ends.Add(deleteAfter)) && !now.Before(time.UnixMilli(last).Add(lastWarningLead)):
			never, err := f.st.neverPaid(p.Cell.Account)
			if err != nil {
				errs = append(errs, fmt.Errorf("re-read billing before deleting %s: %w", p.Cell.Name, err))
				continue
			}
			if !never {
				continue
			}
			if err := f.removeCell(ctx, p.Cell, p.Cell.Account); err != nil {
				errs = append(errs, fmt.Errorf("delete the never-paid panel %s: %w", p.Cell.Name, err))
				continue
			}
			slog.Info("cloud: deleted a never-paid trial panel", "name", p.Cell.Name)
		}
	}
	return errors.Join(errs...)
}

func (f *front) warnDeletion(ctx context.Context, p trialPanel, kind, in string, now time.Time) error {
	subject := fmt.Sprintf("Your Yawl Cloud panel %s will be deleted in %s", p.Cell.Name, in)
	body := fmt.Sprintf("Your Yawl Cloud trial ended on %s with no card added, so your panel %s will be deleted in %s.\n\n"+
		"What goes: the panel's settings, backup schedules and deploy history. Your apps keep running on your servers.\n\n"+
		"To keep your setup, export it with yawl export (see https://useyawl.com/docs/export), or add a card (%s) to keep the panel: %s/billing\n",
		time.UnixMilli(p.TrialEndsMs).UTC().Format("2 January 2006"), f.cellURL(p.Cell.Name), in, f.cfg.Price, f.cfg.PublicURL)
	if err := f.cfg.Mail.Send(ctx, p.Email, subject, body); err != nil {
		return fmt.Errorf("%s to account %d: %w", kind, p.Cell.Account, err)
	}
	return f.st.mailed(p.Cell.Account, kind, now)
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
