package service

import (
	"testing"
	"time"

	"arcticcargoserver/internal/clock"
	"arcticcargoserver/internal/domain"
)

func monitoredBatteryCabinet(t *testing.T, svc *Service) {
	t.Helper()
	seedBatteryCargo(t, svc, "c1", "owner1")
	if _, err := svc.RegisterSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true}); err != nil {
		t.Fatalf("slot s1: %v", err)
	}
	if _, err := svc.SetThreshold("mon1", "sn1", "s1", "c1", domain.TemperatureRange{Min: 5, Max: 15}); err != nil {
		t.Fatalf("threshold: %v", err)
	}
	if _, err := svc.AssignSlot("disp1", "s1", "c1", 0); err != nil {
		t.Fatalf("assign s1: %v", err)
	}
}

// firstDeviationHandled opens an alarm, acknowledges it and resolves it, i.e. the
// monitoring officer has fully dealt with one excursion.
func firstDeviationHandled(t *testing.T, svc *Service, clk *clock.Fake) domain.Alarm {
	t.Helper()
	alarm, created, err := svc.SubmitReading("mon1", "sn1", 20, svc.clock.Now())
	if err != nil || !created {
		t.Fatalf("first deviation: created=%v err=%v, want an alarm", created, err)
	}
	if err := svc.AckAlarm(alarm.ID, "monitor1"); err != nil {
		t.Fatalf("ack first alarm: %v", err)
	}
	if err := svc.ResolveAlarm(alarm.ID); err != nil {
		t.Fatalf("resolve first alarm: %v", err)
	}
	clk.Advance(2 * time.Hour)
	return alarm
}

func TestSecondDeviationAfterResolutionOpensANewAlarm(t *testing.T) {
	svc, clk, _ := newTestService(t)
	monitoredBatteryCabinet(t, svc)
	first := firstDeviationHandled(t, svc, clk)

	second, created, err := svc.SubmitReading("mon1", "sn1", 18, svc.clock.Now())
	if err != nil {
		t.Fatalf("second deviation: %v", err)
	}
	if !created {
		t.Fatalf("second deviation opened no alarm; caller was handed alarm %s in status %s", second.ID, second.Status)
	}
	if second.ID == first.ID {
		t.Fatalf("second deviation reused alarm %s instead of opening a new one", first.ID)
	}
	if second.Status != domain.AlarmStatusOpen {
		t.Fatalf("second alarm status = %s, want open", second.Status)
	}
	if second.Level != domain.AlarmLevel3 {
		t.Fatalf("second alarm level = %d, want 3 for battery cargo", second.Level)
	}
	if n := len(svc.Alarms()); n != 2 {
		t.Fatalf("alarm ledger has %d entries, want 2", n)
	}
}

func TestSecondDeviationBlocksCustomsClearance(t *testing.T) {
	svc, clk, _ := newTestService(t)
	monitoredBatteryCabinet(t, svc)
	firstDeviationHandled(t, svc, clk)

	// after the first excursion was resolved, clearance is allowed again
	if _, _, err := svc.SubmitReading("mon1", "sn1", 10, svc.clock.Now()); err != nil {
		t.Fatalf("in-range reading: %v", err)
	}
	if _, err := svc.ClearCustoms("c1", "customs1"); err != nil {
		t.Fatalf("clearance after a fully handled excursion: %v", err)
	}

	// a fresh excursion must block clearance again
	svc2, clk2, _ := newTestService(t)
	monitoredBatteryCabinet(t, svc2)
	firstDeviationHandled(t, svc2, clk2)
	if _, _, err := svc2.SubmitReading("mon1", "sn1", 18, svc2.clock.Now()); err != nil {
		t.Fatalf("second deviation: %v", err)
	}
	if _, err := svc2.ClearCustoms("c1", "customs1"); err == nil {
		t.Fatal("customs clearance must be blocked while a new excursion is unresolved")
	}
}

func TestDeviationAfterAcknowledgementOpensANewAlarm(t *testing.T) {
	svc, clk, _ := newTestService(t)
	monitoredBatteryCabinet(t, svc)

	first, created, err := svc.SubmitReading("mon1", "sn1", 20, svc.clock.Now())
	if err != nil || !created {
		t.Fatalf("first deviation: created=%v err=%v", created, err)
	}
	if err := svc.AckAlarm(first.ID, "monitor1"); err != nil {
		t.Fatalf("ack: %v", err)
	}
	clk.Advance(1 * time.Hour)

	second, created, err := svc.SubmitReading("mon1", "sn1", 19, svc.clock.Now())
	if err != nil {
		t.Fatalf("deviation after acknowledgement: %v", err)
	}
	if !created || second.ID == first.ID {
		t.Fatalf("deviation after acknowledgement did not open a new alarm (created=%v id=%s)", created, second.ID)
	}
}

func TestRepeatBreachWhileAlarmOpenStaysIdempotent(t *testing.T) {
	svc, _, _ := newTestService(t)
	monitoredBatteryCabinet(t, svc)

	first, created, err := svc.SubmitReading("mon1", "sn1", 20, svc.clock.Now())
	if err != nil || !created {
		t.Fatalf("first deviation: created=%v err=%v", created, err)
	}
	again, created, err := svc.SubmitReading("mon1", "sn1", 17, svc.clock.Now())
	if err != nil {
		t.Fatalf("repeat breach: %v", err)
	}
	if created {
		t.Fatal("a repeat breach while the alarm is still open must not open a second alarm")
	}
	if again.ID != first.ID {
		t.Fatalf("repeat breach returned alarm %s, want the open alarm %s", again.ID, first.ID)
	}
	if n := len(svc.Alarms()); n != 1 {
		t.Fatalf("alarm ledger has %d entries, want 1", n)
	}
}

func TestRepeatBreachWhileAlarmEscalatedStaysIdempotent(t *testing.T) {
	svc, clk, _ := newTestService(t)
	monitoredBatteryCabinet(t, svc)

	if _, created, err := svc.SubmitReading("mon1", "sn1", 20, svc.clock.Now()); err != nil || !created {
		t.Fatalf("first deviation: created=%v err=%v", created, err)
	}
	clk.Advance(31 * time.Minute)
	if n := len(svc.EscalateOverdue()); n != 1 {
		t.Fatalf("escalated %d alarms, want 1", n)
	}
	if _, created, err := svc.SubmitReading("mon1", "sn1", 21, svc.clock.Now()); err != nil || created {
		t.Fatalf("breach while escalated: created=%v err=%v, want created=false", created, err)
	}
	if n := len(svc.Alarms()); n != 1 {
		t.Fatalf("alarm ledger has %d entries, want 1", n)
	}
}
