package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/behzodhalil/yawl/internal/server/notify"
	"github.com/behzodhalil/yawl/internal/server/store"
	"github.com/behzodhalil/yawl/internal/server/updateguard"
)

func (a *App) TakeUpdateResult(ctx context.Context, data string) error {
	path := filepath.Join(data, updateguard.ResultFile)
	r, err := updateguard.ReadResult(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	kind, m := updateAnnouncement(r, data)
	if kind != "" {
		if err := Announce(ctx, a.St.Q, a.Now().UnixMilli(), kind, "panel", "system", m); err != nil {
			return err
		}
	}
	return os.Rename(path, filepath.Join(data, updateguard.SeenFile))
}

func updateAnnouncement(r updateguard.Result, data string) (string, notify.Message) {
	switch r.Outcome {
	case "rolled_back":
		return "panel.update.rolled_back", PanelUpdateRolledBack(r.From, r.To, r.Reason)
	case "blocked":
		var f struct {
			Floor string `json:"floor"`
		}
		if b, err := os.ReadFile(store.FloorFile(data)); err == nil {
			json.Unmarshal(b, &f)
		}
		return "panel.update.blocked", PanelUpdateBlocked(r.To, f.Floor, r.Reason)
	}
	return "", notify.Message{}
}
