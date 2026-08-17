package transport

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"arcticcargoserver/internal/clock"
)

func seedMonitoredCabinet(t *testing.T, srv *httptest.Server) {
	t.Helper()
	if code, _ := doJSON(t, srv, http.MethodPost, "/cargo", map[string]any{
		"id": "c1", "owner_id": "owner1", "type": "power_battery",
		"requested_min": 6, "requested_max": 14, "insurance_value": 1000,
	}); code != http.StatusCreated {
		t.Fatalf("declare c1: %d", code)
	}
	doJSON(t, srv, http.MethodPost, "/slots", map[string]any{"id": "s1", "section": "A", "near_cooler": true})
	doJSON(t, srv, http.MethodPost, "/sensors/threshold", map[string]any{
		"monitor_id": "mon", "sensor_id": "sn1", "slot_id": "s1", "cargo_id": "c1",
		"threshold_min": 5, "threshold_max": 15,
	})
	doJSON(t, srv, http.MethodPost, "/loading-plan/assign", map[string]any{
		"dispatcher_id": "disp", "slot_id": "s1", "cargo_id": "c1", "expected_version": 0,
	})
}

func submitReading(t *testing.T, srv *httptest.Server, value float64) (string, bool) {
	t.Helper()
	code, body := doJSON(t, srv, http.MethodPost, "/sensors/sn1/reading", map[string]any{
		"monitor_id": "mon", "value": value,
	})
	if code != http.StatusOK {
		t.Fatalf("reading %.1f: status %d body %v", value, code, body)
	}
	created, _ := body["created"].(bool)
	alarm, _ := body["alarm"].(map[string]any)
	id, _ := alarm["id"].(string)
	return id, created
}

func handleFirstExcursion(t *testing.T, srv *httptest.Server, clk *clock.Fake) string {
	t.Helper()
	id, created := submitReading(t, srv, 20)
	if !created {
		t.Fatal("first deviation opened no alarm")
	}
	if code, body := doJSON(t, srv, http.MethodPost, "/alarms/"+id+"/ack", map[string]any{"responder_id": "monitor1"}); code != http.StatusOK {
		t.Fatalf("ack: status %d body %v", code, body)
	}
	if code, body := doJSON(t, srv, http.MethodPost, "/alarms/"+id+"/resolve", nil); code != http.StatusOK {
		t.Fatalf("resolve: status %d body %v", code, body)
	}
	clk.Advance(2 * time.Hour)
	return id
}

func TestHTTPSecondExcursionOpensANewAlarm(t *testing.T) {
	_, clk, srv := newTestServer(t)
	seedMonitoredCabinet(t, srv)
	first := handleFirstExcursion(t, srv, clk)

	second, created := submitReading(t, srv, 18)
	if !created {
		t.Fatalf("second excursion reported created=false and handed back alarm %s", second)
	}
	if second == first {
		t.Fatalf("second excursion reused alarm %s", first)
	}
	code, body := doJSON(t, srv, http.MethodPost, "/alarms/"+second+"/ack", map[string]any{"responder_id": "monitor1"})
	if code != http.StatusOK {
		t.Fatalf("acknowledging the second alarm: status %d body %v", code, body)
	}
}

func TestHTTPCustomsBlockedByAnUnresolvedSecondExcursion(t *testing.T) {
	_, clk, srv := newTestServer(t)
	seedMonitoredCabinet(t, srv)
	handleFirstExcursion(t, srv, clk)

	submitReading(t, srv, 18)
	code, body := doJSON(t, srv, http.MethodPost, "/customs/c1/clear", map[string]any{"specialist_id": "customs1"})
	if code != http.StatusConflict {
		t.Fatalf("customs clearance returned status %d, want 409 while a new excursion is unresolved; body %v", code, body)
	}
}

func TestHTTPCustomsClearsAfterEveryExcursionIsResolved(t *testing.T) {
	_, clk, srv := newTestServer(t)
	seedMonitoredCabinet(t, srv)
	handleFirstExcursion(t, srv, clk)

	second, created := submitReading(t, srv, 18)
	if !created {
		t.Fatalf("second excursion opened no alarm (handed back %s)", second)
	}
	doJSON(t, srv, http.MethodPost, "/alarms/"+second+"/ack", map[string]any{"responder_id": "monitor1"})
	if code, body := doJSON(t, srv, http.MethodPost, "/alarms/"+second+"/resolve", nil); code != http.StatusOK {
		t.Fatalf("resolving the second alarm: status %d body %v", code, body)
	}
	submitReading(t, srv, 10)
	if code, body := doJSON(t, srv, http.MethodPost, "/customs/c1/clear", map[string]any{"specialist_id": "customs1"}); code != http.StatusOK {
		t.Fatalf("customs clearance returned status %d, want 200; body %v", code, body)
	}
}
