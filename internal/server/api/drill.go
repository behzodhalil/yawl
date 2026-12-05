package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/behzodhalil/yawl/internal/server/app"
	"github.com/behzodhalil/yawl/internal/server/store/db"
)

const drillsShown = 30

type DrillView struct {
	ID         string `json:"id"`
	BackupID   string `json:"backup_id"`
	State      string `json:"state"`
	Cause      string `json:"cause,omitempty"`
	RestoreMs  int64  `json:"restore_ms,omitempty"`
	Tables     int64  `json:"tables,omitempty"`
	Keys       *int64 `json:"keys,omitempty"`
	Files      *int64 `json:"files,omitempty"`
	CreatedAt  int64  `json:"created_at"`
	FinishedAt int64  `json:"finished_at,omitempty"`
}

type DrillStatusView struct {
	Supported    bool        `json:"supported"`
	Reason       string      `json:"reason,omitempty"`
	Enabled      bool        `json:"enabled"`
	PanelEnabled bool        `json:"panel_enabled"`
	LastOK       *DrillView  `json:"last_ok"`
	Drills       []DrillView `json:"drills"`
	RPOMs        int64       `json:"rpo_ms"`
	RTOMs        int64       `json:"rto_ms"`
}

type drillSwitch struct {
	Enabled bool `json:"enabled"`
}

func (h *handler) routesDrill(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/services/{project}/{env}/{name}/drills", h.drills)
	mux.HandleFunc("POST /api/services/{project}/{env}/{name}/drills", h.runDrill)
	mux.HandleFunc("PUT /api/services/{project}/{env}/{name}/drill", h.setServiceDrill)
	mux.HandleFunc("GET /api/settings/drill", h.drillSetting)
	mux.HandleFunc("PUT /api/settings/drill", h.setDrillSetting)
}

func drillView(d db.Drill, kind string) DrillView {
	var rows map[string]int64
	json.Unmarshal([]byte(d.TablesJson), &rows)
	v := DrillView{ID: d.ID, BackupID: d.BackupID, State: d.State, Cause: d.Cause, RestoreMs: d.RestoreMs, Tables: int64(len(rows)),
		CreatedAt: d.CreatedAt, FinishedAt: d.FinishedAt.Int64}
	if n, ok := rows["files"]; ok && d.Volume != "" {
		v.Tables, v.Files = 0, &n
	} else if n, ok := rows["keys"]; ok && kind == "valkey" {
		v.Tables, v.Keys = 0, &n
	}
	return v
}

func (h *handler) drills(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service(w, r)
	if !ok {
		return
	}
	q := h.a.St.Q
	volume := r.URL.Query().Get("volume")
	out := DrillStatusView{PanelEnabled: app.DrillsOn(r.Context(), q), Drills: []DrillView{}}
	full, err := q.GetService(r.Context(), svc.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := app.CheckDrillTarget(full, volume); err != nil {
		out.Reason = err.Error()
		writeJSON(w, out)
		return
	}
	out.Supported = true
	out.Enabled = full.Drill == 1
	rows, err := q.ListDrills(r.Context(), db.ListDrillsParams{ServiceID: svc.ID, Volume: volume, Limit: drillsShown})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, d := range rows {
		out.Drills = append(out.Drills, drillView(d, full.Kind))
	}
	if d, err := q.LatestOKDrill(r.Context(), db.LatestOKDrillParams{ServiceID: svc.ID, Volume: volume}); err == nil {
		v := drillView(d, full.Kind)
		out.LastOK = &v
	} else if !errors.Is(err, sql.ErrNoRows) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if rpo, ok := h.a.RPO(r.Context(), svc.ID, volume, h.a.Now()); ok {
		out.RPOMs = rpo.Milliseconds()
	}
	if rto, ok := h.a.RTO(r.Context(), svc.ID, volume); ok {
		out.RTOMs = rto.Milliseconds()
	}
	writeJSON(w, out)
}

func (h *handler) runDrill(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service(w, r)
	if !ok {
		return
	}
	var in struct {
		Volume string `json:"volume"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, `the body is empty or {"volume": "<name>"}`, http.StatusBadRequest)
		return
	}
	id, err := h.a.QueueDrill(r.Context(), svc.ID, in.Volume, actor(r))
	if err != nil {
		drillError(w, err)
		return
	}
	writeJSON(w, map[string]string{"id": id})
}

func drillError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	if errors.Is(err, app.ErrDrillsOff) || errors.Is(err, app.ErrNoDrillTarget) || errors.Is(err, app.ErrNotCreated) || errors.Is(err, app.ErrNotDeployed) {
		code = http.StatusBadRequest
	}
	http.Error(w, err.Error(), code)
}

func readSwitch(w http.ResponseWriter, r *http.Request) (bool, bool) {
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in); err != nil || in.Enabled == nil {
		http.Error(w, `the body is {"enabled": true} or {"enabled": false}`, http.StatusBadRequest)
		return false, false
	}
	return *in.Enabled, true
}

func (h *handler) setServiceDrill(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service(w, r)
	if !ok {
		return
	}
	on, ok := readSwitch(w, r)
	if !ok {
		return
	}
	if err := h.a.SetServiceDrill(r.Context(), svc.ID, on); err != nil {
		drillError(w, err)
		return
	}
	writeJSON(w, drillSwitch{on})
}

func (h *handler) drillSetting(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, drillSwitch{app.DrillsOn(r.Context(), h.a.St.Q)})
}

func (h *handler) setDrillSetting(w http.ResponseWriter, r *http.Request) {
	on, ok := readSwitch(w, r)
	if !ok {
		return
	}
	if err := h.a.SetDrills(r.Context(), on); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, drillSwitch{on})
}
