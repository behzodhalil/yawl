package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/behzodhalil/yawl/internal/server/updateguard"
	"github.com/behzodhalil/yawl/internal/server/workers"
	"github.com/behzodhalil/yawl/internal/update"
)

func (h *handler) routesUpdate(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/update", h.updateState)
	mux.HandleFunc("POST /api/update", h.updateNow)
	mux.HandleFunc("POST /api/update/rollback", h.updateRollback)
	mux.HandleFunc("DELETE /api/update/result", h.dismissUpdateResult)
}

const (
	refuseCloud      = "The cloud updates this panel."
	refuseChecking   = "an update is still being checked"
	refuseRestarting = "the panel is restarting"
	refuseNoPrev     = "There is no earlier version to go back to."
)

var errDev = errors.New("This is a development build; it does not update itself.")

func (h *handler) devBuild() bool { return h.d.Version == "" || h.d.Version == "dev" }

func (h *handler) updater() (update.Updater, error) {
	if h.devBuild() {
		return update.Updater{}, errDev
	}
	if h.d.Updater == nil {
		return update.Default("")
	}
	return h.d.Updater()
}

func (h *handler) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]string{"version": h.d.Version})
}

func (h *handler) guardAvailable() bool { return h.d.GuardAvailable != nil && h.d.GuardAvailable() }

func (h *handler) floor(ctx context.Context) (string, error) {
	if h.d.Floor != nil {
		return h.d.Floor(ctx, h.d.Version)
	}
	return h.a.St.Floor(ctx, h.d.Version)
}

func (h *handler) previous() string {
	p, err := updateguard.ReadPrev(h.d.Data)
	if err != nil {
		return ""
	}
	if _, err := os.Stat(h.d.Exe + ".prev"); err != nil {
		return ""
	}
	return p.Version
}

func (h *handler) prevBlocked(ctx context.Context, prev string) (string, error) {
	floor, err := h.floor(ctx)
	if err != nil || floor == "" || !update.Older(prev, floor) {
		return "", err
	}
	return fmt.Sprintf("A change in v%s cannot be undone by going back past v%s.", h.d.Version, floor), nil
}

func (h *handler) refuseBusy(w http.ResponseWriter) {
	if h.restarting.Load() {
		http.Error(w, refuseRestarting, http.StatusConflict)
		return
	}
	http.Error(w, refuseChecking, http.StatusConflict)
}

func (h *handler) checking() bool {
	if updateguard.Checking(h.d.Data, time.Now()) {
		return true
	}
	_, err := os.Stat(filepath.Join(h.d.Data, updateguard.ResultFile))
	return err == nil
}

func (h *handler) updateState(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"current": h.d.Version, "guard": h.guardAvailable(), "checking": h.checking()}
	if prev := h.previous(); prev != "" {
		out["prev"] = prev
		blocked, err := h.prevBlocked(r.Context(), prev)
		if err != nil {
			blocked = "Could not read which versions the data allows: " + err.Error()
		}
		if blocked != "" {
			out["prev_blocked"] = blocked
		}
	}
	if res, err := updateguard.ReadResult(filepath.Join(h.d.Data, updateguard.SeenFile)); err == nil {
		out["result"] = res
	}
	u, err := h.updater()
	if err != nil {
		out["error"] = err.Error()
		writeJSON(w, out)
		return
	}
	latest, err := u.LatestVersion(r.Context())
	out["latest"] = latest
	if err != nil {
		out["error"] = "Could not ask for the latest release: " + err.Error()
	}
	writeJSON(w, out)
}

func (h *handler) updateNow(w http.ResponseWriter, r *http.Request) {
	if h.d.Managed {
		http.Error(w, refuseCloud, http.StatusConflict)
		return
	}
	var in struct {
		Version    string
		SkipBackup bool `json:"skip_backup"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in)
	u, err := h.updater()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if !h.swapping.TryLock() {
		h.refuseBusy(w)
		return
	}
	swapped := false
	defer func() {
		if !swapped {
			h.swapping.Unlock()
		}
	}()
	if updateguard.Checking(h.d.Data, time.Now()) {
		http.Error(w, refuseChecking, http.StatusConflict)
		return
	}
	v := strings.TrimPrefix(in.Version, "v")
	if v == "" {
		if v, err = u.LatestVersion(r.Context()); err != nil {
			http.Error(w, "Could not ask for the latest release: "+err.Error(), http.StatusBadGateway)
			return
		}
		if unsignedLatestIsDowngrade := update.Older(v, h.d.Version); unsignedLatestIsDowngrade {
			http.Error(w, "The latest release (v"+v+") is older than this panel (v"+h.d.Version+"); name the version to go back.", http.StatusConflict)
			return
		}
	}
	if v == h.d.Version {
		http.Error(w, "The panel already runs v"+v+".", http.StatusConflict)
		return
	}
	path, err := u.Fetch(r.Context(), v, goruntime.GOOS, goruntime.GOARCH, filepath.Dir(h.d.Exe))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	backup, err := h.backupFirst(r.Context(), in.SkipBackup)
	if err != nil {
		os.Remove(path)
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err := updateguard.WritePrev(h.d.Data, updateguard.Prev{Version: h.d.Version}); err != nil {
		os.Remove(path)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := update.SwapKeepingPrev(path, h.d.Exe); err != nil {
		os.Remove(filepath.Join(h.d.Data, updateguard.PrevFile))
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	swapped = true
	h.restarting.Store(true)
	h.acceptAndRestart(w, map[string]any{"version": v, "backup": backup, "guard": h.startGuard(h.d.Version, v)})
}

func (h *handler) updateRollback(w http.ResponseWriter, r *http.Request) {
	if h.d.Managed {
		http.Error(w, refuseCloud, http.StatusConflict)
		return
	}
	if h.devBuild() {
		http.Error(w, errDev.Error(), http.StatusConflict)
		return
	}
	var in struct {
		SkipBackup bool `json:"skip_backup"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in)
	if !h.swapping.TryLock() {
		h.refuseBusy(w)
		return
	}
	swapped := false
	defer func() {
		if !swapped {
			h.swapping.Unlock()
		}
	}()
	if updateguard.Checking(h.d.Data, time.Now()) {
		http.Error(w, refuseChecking, http.StatusConflict)
		return
	}
	prev := h.previous()
	if prev == "" {
		http.Error(w, refuseNoPrev, http.StatusConflict)
		return
	}
	blocked, err := h.prevBlocked(r.Context(), prev)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if blocked != "" {
		http.Error(w, blocked, http.StatusConflict)
		return
	}
	backup, err := h.backupFirst(r.Context(), in.SkipBackup)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err := updateguard.WritePrev(h.d.Data, updateguard.Prev{Version: h.d.Version}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := update.SwapWithPrev(h.d.Exe); err != nil {
		if back := updateguard.WritePrev(h.d.Data, updateguard.Prev{Version: prev}); back != nil {
			err = errors.Join(err, back)
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	swapped = true
	h.restarting.Store(true)
	h.acceptAndRestart(w, map[string]any{"version": prev, "backup": backup, "guard": h.startGuard(h.d.Version, prev)})
}

func (h *handler) dismissUpdateResult(w http.ResponseWriter, r *http.Request) {
	if err := os.Remove(filepath.Join(h.d.Data, updateguard.SeenFile)); err != nil && !os.IsNotExist(err) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) backupFirst(ctx context.Context, skip bool) (string, error) {
	if skip || h.d.RunSelfBackup == nil {
		return "skipped", nil
	}
	err := h.d.RunSelfBackup(ctx)
	switch {
	case errors.Is(err, workers.ErrNoStorage) || errors.Is(err, workers.ErrNoRecovery):
		return "none: " + err.Error(), nil
	case err != nil:
		return "", errors.New("The backup before the update failed: " + err.Error() + ". Fix it, or update without a backup.")
	}
	return "taken", nil
}

func (h *handler) startGuard(from, to string) bool {
	if !h.guardAvailable() || h.d.StartGuard == nil || h.d.ProbeGuard == nil || h.d.ProbeGuard(h.d.Exe+".prev") < updateguard.GuardProtocol {
		return false
	}
	if downgrade := update.Older(to, from); downgrade && h.d.ProbeGuard(h.d.Exe) < updateguard.GuardProtocol {
		return false
	}
	data, err := filepath.Abs(h.d.Data)
	if err != nil {
		return false
	}
	if err := updateguard.WriteLock(data, time.Now()); err != nil {
		return false
	}
	err = h.d.StartGuard([]string{h.d.Exe + ".prev", "server", "update-guard",
		"--exe", h.d.Exe, "--data", data, "--listen", h.d.Listen, "--from", from, "--to", to})
	if err != nil {
		os.Remove(filepath.Join(data, updateguard.LockFile))
		return false
	}
	return true
}

func (h *handler) acceptAndRestart(w http.ResponseWriter, body map[string]any) {
	w.WriteHeader(http.StatusAccepted)
	writeJSON(w, body)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if h.d.Restart != nil {
		h.d.Restart()
	}
}
