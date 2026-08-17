package transport

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"arcticcargoserver/internal/clock"
	"arcticcargoserver/internal/service"
	"arcticcargoserver/internal/store"
	"arcticcargoserver/internal/worker"
)

func newTestServer(t *testing.T) (*service.Service, *clock.Fake, *httptest.Server) {
	t.Helper()
	clk := clock.NewFake(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC))
	st := store.New(filepath.Join(t.TempDir(), "state.json"))
	svc := service.New(st, clk)
	counter := 0
	svc.SetIDFunc(func() string {
		counter++
		return "alm-" + itoaHttp(counter)
	})
	wrk := worker.New(svc, clk, time.Hour)
	srv := httptest.NewServer(New(svc, wrk))
	t.Cleanup(srv.Close)
	return svc, clk, srv
}

func itoaHttp(n int) string {
	const d = "0123456789"
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{d[n%10]}, b...)
		n /= 10
	}
	return string(b)
}

func doJSON(t *testing.T, srv *httptest.Server, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, srv.URL+path, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestHTTP_Health(t *testing.T) {
	_, _, srv := newTestServer(t)
	code, body := doJSON(t, srv, http.MethodGet, "/health", nil)
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	if body["status"] != "ok" {
		t.Fatalf("expected ok, got %v", body["status"])
	}
}

func TestHTTP_DeclareAndGetCargo(t *testing.T) {
	_, _, srv := newTestServer(t)
	code, _ := doJSON(t, srv, http.MethodPost, "/cargo", map[string]any{
		"id": "c1", "owner_id": "owner1", "type": "energy_storage",
		"requested_min": 6, "requested_max": 14, "insurance_value": 1000,
	})
	if code != http.StatusCreated {
		t.Fatalf("expected 201, got %d", code)
	}
	code, body := doJSON(t, srv, http.MethodGet, "/cargo/c1", nil)
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	if body["status"] != "declared" {
		t.Fatalf("expected declared, got %v", body["status"])
	}
	// invalid battery range should be rejected
	code, _ = doJSON(t, srv, http.MethodPost, "/cargo", map[string]any{
		"id": "bad", "owner_id": "owner1", "type": "power_battery",
		"requested_min": 0, "requested_max": 20, "insurance_value": 1000,
	})
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range battery, got %d", code)
	}
}

func TestHTTP_AssignSlotConcurrencyConflict(t *testing.T) {
	_, _, srv := newTestServer(t)
	doJSON(t, srv, http.MethodPost, "/cargo", map[string]any{
		"id": "c1", "owner_id": "o1", "type": "energy_storage",
		"requested_min": 6, "requested_max": 14, "insurance_value": 1,
	})
	doJSON(t, srv, http.MethodPost, "/cargo", map[string]any{
		"id": "c2", "owner_id": "o2", "type": "energy_storage",
		"requested_min": 6, "requested_max": 14, "insurance_value": 1,
	})
	doJSON(t, srv, http.MethodPost, "/slots", map[string]any{"id": "s1", "section": "A", "near_cooler": true})
	doJSON(t, srv, http.MethodPost, "/slots", map[string]any{"id": "s2", "section": "B", "near_cooler": true})

	// dispatcher B commits first at version 0
	code, _ := doJSON(t, srv, http.MethodPost, "/loading-plan/assign", map[string]any{
		"dispatcher_id": "dispB", "slot_id": "s2", "cargo_id": "c2", "expected_version": 0,
	})
	if code != http.StatusOK {
		t.Fatalf("first assign expected 200, got %d", code)
	}
	// dispatcher A using stale version 0 must receive a 409 with the latest plan
	code, body := doJSON(t, srv, http.MethodPost, "/loading-plan/assign", map[string]any{
		"dispatcher_id": "dispA", "slot_id": "s1", "cargo_id": "c1", "expected_version": 0,
	})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 conflict, got %d", code)
	}
	latest, ok := body["latest_plan"].(map[string]any)
	if !ok {
		t.Fatal("expected latest_plan in conflict response")
	}
	if int64(latest["version"].(float64)) != 1 {
		t.Fatalf("expected latest plan version 1, got %v", latest["version"])
	}
}

func TestHTTP_SubmitReadingAndAckAlarm(t *testing.T) {
	_, clk, srv := newTestServer(t)
	doJSON(t, srv, http.MethodPost, "/cargo", map[string]any{
		"id": "c1", "owner_id": "o1", "type": "power_battery",
		"requested_min": 6, "requested_max": 14, "insurance_value": 1,
	})
	doJSON(t, srv, http.MethodPost, "/slots", map[string]any{"id": "s1", "section": "A", "near_cooler": true})
	doJSON(t, srv, http.MethodPost, "/sensors/threshold", map[string]any{
		"monitor_id": "mon", "sensor_id": "sn1", "slot_id": "s1", "cargo_id": "c1",
		"threshold_min": 5, "threshold_max": 15,
	})
	doJSON(t, srv, http.MethodPost, "/loading-plan/assign", map[string]any{
		"dispatcher_id": "disp", "slot_id": "s1", "cargo_id": "c1", "expected_version": 0,
	})
	clk.Advance(1 * time.Hour)
	// deviating reading opens a level-3 alarm
	code, body := doJSON(t, srv, http.MethodPost, "/sensors/sn1/reading", map[string]any{
		"monitor_id": "mon", "value": 20,
	})
	if code != http.StatusOK {
		t.Fatalf("reading expected 200, got %d", code)
	}
	if body["created"] != true {
		t.Fatalf("expected alarm created, got %v", body["created"])
	}
	alarm := body["alarm"].(map[string]any)
	alarmID := alarm["id"].(string)
	if int(alarm["level"].(float64)) != 3 {
		t.Fatalf("expected level 3, got %v", alarm["level"])
	}
	// acknowledge the alarm
	code, _ = doJSON(t, srv, http.MethodPost, "/alarms/"+alarmID+"/ack", map[string]any{"responder_id": "monitor1"})
	if code != http.StatusOK {
		t.Fatalf("ack expected 200, got %d", code)
	}
}

func TestHTTP_SlotAdjustmentConfirm(t *testing.T) {
	_, clk, srv := newTestServer(t)
	doJSON(t, srv, http.MethodPost, "/cargo", map[string]any{
		"id": "c1", "owner_id": "owner1", "type": "energy_storage",
		"requested_min": 6, "requested_max": 14, "insurance_value": 1,
	})
	doJSON(t, srv, http.MethodPost, "/slots", map[string]any{"id": "s1", "section": "A", "near_cooler": true})
	doJSON(t, srv, http.MethodPost, "/slots", map[string]any{"id": "s2", "section": "A", "near_cooler": true})
	doJSON(t, srv, http.MethodPost, "/loading-plan/assign", map[string]any{
		"dispatcher_id": "disp", "slot_id": "s1", "cargo_id": "c1", "expected_version": 0,
	})
	clk.Advance(1 * time.Hour)
	// request a move; not yet applied
	code, body := doJSON(t, srv, http.MethodPost, "/adjustments", map[string]any{
		"cargo_id": "c1", "from_slot": "s1", "to_slot": "s2", "reason": "rebalance", "requested_by": "disp",
	})
	if code != http.StatusCreated {
		t.Fatalf("request adjustment expected 201, got %d", code)
	}
	adjID := body["id"].(string)
	// confirm with the wrong owner fails
	code, _ = doJSON(t, srv, http.MethodPost, "/adjustments/"+adjID+"/confirm", map[string]any{"owner_id": "intruder"})
	if code != http.StatusBadRequest {
		t.Fatalf("wrong owner confirm expected 400, got %d", code)
	}
	// confirm with the correct owner applies the move
	code, _ = doJSON(t, srv, http.MethodPost, "/adjustments/"+adjID+"/confirm", map[string]any{"owner_id": "owner1"})
	if code != http.StatusOK {
		t.Fatalf("confirm expected 200, got %d", code)
	}
	code, plan := doJSON(t, srv, http.MethodGet, "/loading-plan", nil)
	if code != http.StatusOK {
		t.Fatalf("get plan expected 200, got %d", code)
	}
	assign := plan["assignments"].(map[string]any)
	if assign["s1"] != nil || assign["s2"] != "c1" {
		t.Fatalf("plan should reflect the move: %+v", assign)
	}
}

func TestHTTP_ClearCustomsBlocked(t *testing.T) {
	_, clk, srv := newTestServer(t)
	doJSON(t, srv, http.MethodPost, "/cargo", map[string]any{
		"id": "c1", "owner_id": "o1", "type": "energy_storage",
		"requested_min": 6, "requested_max": 14, "insurance_value": 1,
	})
	doJSON(t, srv, http.MethodPost, "/slots", map[string]any{"id": "s1", "section": "A", "near_cooler": true})
	doJSON(t, srv, http.MethodPost, "/sensors/threshold", map[string]any{
		"monitor_id": "mon", "sensor_id": "sn1", "slot_id": "s1", "cargo_id": "c1",
		"threshold_min": 5, "threshold_max": 15,
	})
	doJSON(t, srv, http.MethodPost, "/loading-plan/assign", map[string]any{
		"dispatcher_id": "disp", "slot_id": "s1", "cargo_id": "c1", "expected_version": 0,
	})
	clk.Advance(1 * time.Hour)
	// open an alarm and leave it unacknowledged
	doJSON(t, srv, http.MethodPost, "/sensors/sn1/reading", map[string]any{"monitor_id": "mon", "value": 20})
	// customs clearance must be blocked
	code, body := doJSON(t, srv, http.MethodPost, "/customs/c1/clear", map[string]any{"specialist_id": "customs1"})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 for blocked customs, got %d", code)
	}
	if body["error"] == nil {
		t.Fatal("expected error message")
	}
}

func TestHTTP_WorkerTick(t *testing.T) {
	_, _, srv := newTestServer(t)
	code, body := doJSON(t, srv, http.MethodPost, "/worker/tick", nil)
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	if _, ok := body["escalated_alarms"]; !ok {
		t.Fatalf("expected report fields, got %v", body)
	}
}
