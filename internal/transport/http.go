// Package transport exposes the Arctic-cargo workflow over a JSON HTTP API using
// only the standard library. Routing uses Go 1.22+ method-and-path patterns.
package transport

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"arcticcargoserver/internal/domain"
	"arcticcargoserver/internal/service"
	"arcticcargoserver/internal/worker"
)

// Handler bundles the service and worker behind an http.Handler.
type Handler struct {
	svc *service.Service
	wrk *worker.Worker
}

// New returns the HTTP handler.
func New(svc *service.Service, wrk *worker.Worker) http.Handler {
	h := &Handler{svc: svc, wrk: wrk}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", h.health)
	mux.HandleFunc("POST /cargo", h.declareCargo)
	mux.HandleFunc("GET /cargo", h.listCargo)
	mux.HandleFunc("GET /cargo/{id}", h.getCargo)
	mux.HandleFunc("POST /slots", h.registerSlot)
	mux.HandleFunc("GET /loading-plan", h.getPlan)
	mux.HandleFunc("POST /loading-plan/assign", h.assignSlot)
	mux.HandleFunc("POST /sensors/threshold", h.setThreshold)
	mux.HandleFunc("POST /sensors/{id}/reading", h.submitReading)
	mux.HandleFunc("POST /sensors/{id}/offline", h.markOffline)
	mux.HandleFunc("POST /sensors/{id}/recover", h.recoverSensor)
	mux.HandleFunc("POST /alarms/{id}/ack", h.ackAlarm)
	mux.HandleFunc("POST /alarms/{id}/resolve", h.resolveAlarm)
	mux.HandleFunc("POST /cooling/confirm", h.confirmCooling)
	mux.HandleFunc("POST /adjustments", h.requestAdjustment)
	mux.HandleFunc("POST /adjustments/{id}/confirm", h.confirmAdjustment)
	mux.HandleFunc("GET /cargo/{id}/temperature-record", h.temperatureRecord)
	mux.HandleFunc("POST /customs/{cargoId}/clear", h.clearCustoms)
	mux.HandleFunc("POST /worker/tick", h.workerTick)
	return mux
}

func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// --- request / response shapes ---

type declareCargoReq struct {
	ID             string  `json:"id"`
	OwnerID        string  `json:"owner_id"`
	Type           string  `json:"type"`
	RequestedMin   float64 `json:"requested_min"`
	RequestedMax   float64 `json:"requested_max"`
	InsuranceValue float64 `json:"insurance_value"`
}

func (h *Handler) declareCargo(w http.ResponseWriter, r *http.Request) {
	var req declareCargoReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	decl := domain.CargoDeclaration{
		ID:             req.ID,
		OwnerID:        req.OwnerID,
		Type:           domain.CargoType(req.Type),
		RequestedRange: domain.TemperatureRange{Min: req.RequestedMin, Max: req.RequestedMax},
		InsuranceValue: req.InsuranceValue,
		DeclaredAt:     time.Now(),
	}
	saved, err := h.svc.DeclareCargo(decl)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (h *Handler) listCargo(w http.ResponseWriter, r *http.Request) {
	out := h.svc.CargoList()
	writeJSON(w, http.StatusOK, map[string]any{"cargos": out})
}

func (h *Handler) getCargo(w http.ResponseWriter, r *http.Request) {
	c, ok := h.svc.Cargo(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("cargo not found"))
		return
	}
	writeJSON(w, http.StatusOK, c)
}

type registerSlotReq struct {
	ID         string `json:"id"`
	Section    string `json:"section"`
	NearCooler bool   `json:"near_cooler"`
}

func (h *Handler) registerSlot(w http.ResponseWriter, r *http.Request) {
	var req registerSlotReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	slot, err := h.svc.RegisterSlot(domain.Slot{ID: req.ID, Section: req.Section, NearCooler: req.NearCooler})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, slot)
}

func (h *Handler) getPlan(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.svc.Plan())
}

type assignSlotReq struct {
	DispatcherID    string `json:"dispatcher_id"`
	SlotID          string `json:"slot_id"`
	CargoID         string `json:"cargo_id"`
	ExpectedVersion int64  `json:"expected_version"`
}

func (h *Handler) assignSlot(w http.ResponseWriter, r *http.Request) {
	var req assignSlotReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	plan, err := h.svc.AssignSlot(req.DispatcherID, req.SlotID, req.CargoID, req.ExpectedVersion)
	if err != nil {
		if errors.Is(err, domain.ErrConcurrencyConflict) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":       err.Error(),
				"latest_plan": plan,
			})
			return
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

type setThresholdReq struct {
	MonitorID    string  `json:"monitor_id"`
	SensorID     string  `json:"sensor_id"`
	SlotID       string  `json:"slot_id"`
	CargoID      string  `json:"cargo_id"`
	ThresholdMin float64 `json:"threshold_min"`
	ThresholdMax float64 `json:"threshold_max"`
}

func (h *Handler) setThreshold(w http.ResponseWriter, r *http.Request) {
	var req setThresholdReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	sn, err := h.svc.SetThreshold(req.MonitorID, req.SensorID, req.SlotID, req.CargoID,
		domain.TemperatureRange{Min: req.ThresholdMin, Max: req.ThresholdMax})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, sn)
}

type submitReadingReq struct {
	MonitorID string  `json:"monitor_id"`
	Value     float64 `json:"value"`
}

func (h *Handler) submitReading(w http.ResponseWriter, r *http.Request) {
	var req submitReadingReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	alarm, created, err := h.svc.SubmitReading(req.MonitorID, r.PathValue("id"), req.Value, time.Now())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"alarm": alarm, "created": created})
}

func (h *Handler) markOffline(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.MarkSensorOffline(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "offline"})
}

type recoverSensorReq struct {
	Readings []domain.TemperatureReading `json:"readings"`
}

func (h *Handler) recoverSensor(w http.ResponseWriter, r *http.Request) {
	var req recoverSensorReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	res, err := h.svc.RecoverSensor(r.PathValue("id"), req.Readings)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type ackAlarmReq struct {
	ResponderID string `json:"responder_id"`
}

func (h *Handler) ackAlarm(w http.ResponseWriter, r *http.Request) {
	var req ackAlarmReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := h.svc.AckAlarm(r.PathValue("id"), req.ResponderID); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "acknowledged"})
}

func (h *Handler) resolveAlarm(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.ResolveAlarm(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "resolved"})
}

type confirmCoolingReq struct {
	Section      string `json:"section"`
	ChiefOfficer string `json:"chief_officer"`
	Operational  bool   `json:"operational"`
}

func (h *Handler) confirmCooling(w http.ResponseWriter, r *http.Request) {
	var req confirmCoolingReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	c, err := h.svc.ConfirmCooling(req.Section, req.ChiefOfficer, req.Operational)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

type requestAdjustmentReq struct {
	CargoID     string `json:"cargo_id"`
	FromSlot    string `json:"from_slot"`
	ToSlot      string `json:"to_slot"`
	Reason      string `json:"reason"`
	RequestedBy string `json:"requested_by"`
}

func (h *Handler) requestAdjustment(w http.ResponseWriter, r *http.Request) {
	var req requestAdjustmentReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	adj, err := h.svc.RequestSlotAdjustment(req.CargoID, req.FromSlot, req.ToSlot, req.Reason, req.RequestedBy)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, adj)
}

type confirmAdjustmentReq struct {
	OwnerID string `json:"owner_id"`
}

func (h *Handler) confirmAdjustment(w http.ResponseWriter, r *http.Request) {
	var req confirmAdjustmentReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	adj, err := h.svc.ConfirmSlotAdjustment(r.PathValue("id"), req.OwnerID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, adj)
}

func (h *Handler) temperatureRecord(w http.ResponseWriter, r *http.Request) {
	recs := h.svc.TemperatureRecord(r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]any{"cargo_id": r.PathValue("id"), "readings": recs, "count": len(recs)})
}

type clearCustomsReq struct {
	SpecialistID string `json:"specialist_id"`
}

func (h *Handler) clearCustoms(w http.ResponseWriter, r *http.Request) {
	var req clearCustomsReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	c, err := h.svc.ClearCustoms(r.PathValue("cargoId"), req.SpecialistID)
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (h *Handler) workerTick(w http.ResponseWriter, r *http.Request) {
	rep := h.wrk.Tick()
	writeJSON(w, http.StatusOK, rep)
}

// --- helpers ---

func decode(r *http.Request, v any) error {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(body) == 0 {
		return errors.New("empty request body")
	}
	return json.Unmarshal(body, v)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
