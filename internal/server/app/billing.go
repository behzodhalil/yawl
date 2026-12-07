package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

var ErrUnpaid = errors.New("New deploys are paused until this panel's subscription is paid; running apps keep running.")

var ErrNoBilling = errors.New("This panel has no billing.")

type Billing struct {
	URL, Token string
	HTTP       *http.Client

	mu   sync.Mutex
	last *BillingState
	at   time.Time

	failed   error
	failedAt time.Time
}

type BillingState struct {
	State       string `json:"state"`
	TrialEndsMs int64  `json:"trial_ends,omitempty"`
	Deploys     bool   `json:"deploys"`
	CardURL     string `json:"card_url,omitempty"`

	Included    int    `json:"included_servers,omitempty"`
	ExtraServer string `json:"extra_server,omitempty"`
}

func (a *App) BillingState(ctx context.Context) (BillingState, error) {
	b := a.Billing
	if b == nil {
		return BillingState{}, ErrNoBilling
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := a.Now()
	if b.last != nil && now.Sub(b.at) < 30*time.Second {
		return *b.last, nil
	}
	if b.last == nil && b.failed != nil && now.Sub(b.failedAt) < 30*time.Second {
		return BillingState{}, b.failed
	}
	s, err := b.ask(ctx, a.usageURL(ctx))
	switch {
	case err == nil:
		b.last, b.at, b.failed = &s, now, nil
	case b.last != nil:
		slog.Warn("billing: the front did not answer", "err", err)
		b.at = now
		return *b.last, nil
	default:
		b.failed, b.failedAt = err, now
		return BillingState{}, err
	}
	return s, nil
}

func (a *App) usageURL(ctx context.Context) string {
	u, err := url.Parse(a.Billing.URL)
	if err != nil {
		return a.Billing.URL
	}
	q := u.Query()
	if n, err := a.St.Q.CountServers(ctx); err != nil {
		slog.Warn("billing: a usage count failed", "count", "servers", "err", err)
	} else {
		q.Set("servers", strconv.FormatInt(n, 10))
	}
	if n, err := a.St.Q.CountServicesLive(ctx); err != nil {
		slog.Warn("billing: a usage count failed", "count", "deploys", "err", err)
	} else {
		q.Set("deploys", strconv.FormatInt(n, 10))
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (b *Billing) ask(ctx context.Context, u string) (BillingState, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return BillingState{}, err
	}
	req.Header.Set("Authorization", "Bearer "+b.Token)
	hc := b.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	res, err := hc.Do(req)
	if err != nil {
		return BillingState{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return BillingState{}, fmt.Errorf("the cloud's front answered %d", res.StatusCode)
	}
	var s BillingState
	return s, json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&s)
}

func (a *App) unpaid(ctx context.Context) error {
	if a.Billing == nil {
		return nil
	}
	s, err := a.BillingState(ctx)
	if err != nil {
		slog.Warn("billing: no answer from the front yet; deploys go on", "err", err)
		return nil
	}
	if !s.Deploys {
		return ErrUnpaid
	}
	return nil
}

func (a *App) ServerCap(ctx context.Context) int {
	if a.Billing != nil {
		if s, err := a.BillingState(ctx); err == nil && s.State == "active" {
			return 0
		}
	}
	return a.Limits.Servers
}
