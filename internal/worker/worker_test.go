package worker

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"arcticcargoserver/internal/clock"
	"arcticcargoserver/internal/domain"
	"arcticcargoserver/internal/service"
	"arcticcargoserver/internal/store"
)

func newTestWorker(t *testing.T) (*Worker, *service.Service, *clock.Fake) {
	t.Helper()
	clk := clock.NewFake(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC))
	st := store.New(filepath.Join(t.TempDir(), "state.json"))
	svc := service.New(st, clk)
	counter := 0
	svc.SetIDFunc(func() string {
		counter++
		return "alm-" + itoa10(counter)
	})
	wrk := New(svc, clk, time.Hour)
	return wrk, svc, clk
}

func itoa10(n int) string {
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

func TestWorker_EscalateOverdueAlarm(t *testing.T) {
	wrk, svc, clk := newTestWorker(t)
	// declare cargo + sensor + a deviating reading to open a level-3 alarm
	svc.DeclareCargo(domain.CargoDeclaration{
		ID: "c1", OwnerID: "o1", Type: domain.CargoTypePowerBattery,
		RequestedRange: domain.TemperatureRange{Min: 6, Max: 14}, InsuranceValue: 1,
	})
	svc.RegisterSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true})
	svc.SetThreshold("mon", "sn1", "s1", "c1", domain.TemperatureRange{Min: 5, Max: 15})
	svc.AssignSlot("disp", "s1", "c1", 0)
	alarm, created, err := svc.SubmitReading("mon", "sn1", 20, clk.Now())
	if err != nil || !created {
		t.Fatalf("expected alarm created, got created=%v err=%v", created, err)
	}
	// before the 30-minute window: tick should not escalate
	rep := wrk.Tick()
	if rep.EscalatedAlarms != 0 {
		t.Fatalf("expected 0 escalations before deadline, got %d", rep.EscalatedAlarms)
	}
	// advance past the 30-minute ack window
	clk.Advance(31 * time.Minute)
	rep = wrk.Tick()
	if rep.EscalatedAlarms != 1 {
		t.Fatalf("expected 1 escalation after deadline, got %d", rep.EscalatedAlarms)
	}
	a, _ := svc.Alarm(alarm.ID)
	if a.Status != domain.AlarmStatusEscalated || !a.OwnerNotified {
		t.Fatalf("alarm should be escalated and owner notified: %+v", a)
	}
	// a subsequent tick must not re-escalate
	rep = wrk.Tick()
	if rep.EscalatedAlarms != 0 {
		t.Fatalf("expected no re-escalation, got %d", rep.EscalatedAlarms)
	}
}

func TestWorker_SensorFailoverOnTick(t *testing.T) {
	wrk, svc, clk := newTestWorker(t)
	svc.DeclareCargo(domain.CargoDeclaration{
		ID: "c1", OwnerID: "o1", Type: domain.CargoTypeEnergyStorage,
		RequestedRange: domain.TemperatureRange{Min: 6, Max: 14}, InsuranceValue: 1,
	})
	svc.RegisterSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true})
	svc.SetThreshold("mon", "sn1", "s1", "c1", domain.TemperatureRange{Min: 5, Max: 15})
	svc.AssignSlot("disp", "s1", "c1", 0)
	if err := svc.MarkSensorOffline("sn1"); err != nil {
		t.Fatal(err)
	}
	// before 2h: no failover
	clk.Advance(1 * time.Hour)
	if rep := wrk.Tick(); rep.SwitchedSensors != 0 {
		t.Fatalf("expected 0 failovers before 2h, got %d", rep.SwitchedSensors)
	}
	// after 2h: the worker switches the sensor to the backup recorder and freezes
	clk.Advance(1*time.Hour + time.Minute)
	rep := wrk.Tick()
	if rep.SwitchedSensors != 1 {
		t.Fatalf("expected 1 failover after 2h, got %d", rep.SwitchedSensors)
	}
	sn, _ := svc.Sensor("sn1")
	if sn.Status != domain.SensorStatusBackup || !sn.FrozenAcceptance {
		t.Fatalf("sensor should be backup+frozen: %s frozen=%v", sn.Status, sn.FrozenAcceptance)
	}
}

func TestWorker_CoolingOverdueReminder(t *testing.T) {
	wrk, svc, clk := newTestWorker(t)
	svc.ConfirmCooling("A", "chief1", true)
	clk.Advance(5 * time.Hour)
	if rep := wrk.Tick(); rep.OverdueCooling != 0 {
		t.Fatalf("expected 0 overdue before 6h, got %d", rep.OverdueCooling)
	}
	clk.Advance(1*time.Hour + time.Minute)
	if rep := wrk.Tick(); rep.OverdueCooling != 1 {
		t.Fatalf("expected 1 overdue cooling section, got %d", rep.OverdueCooling)
	}
}

func TestWorker_SnapshotPersists(t *testing.T) {
	wrk, svc, clk := newTestWorker(t)
	svc.DeclareCargo(domain.CargoDeclaration{
		ID: "c1", OwnerID: "o1", Type: domain.CargoTypePhotovoltaic,
		RequestedRange: domain.TemperatureRange{Min: 0, Max: 40}, InsuranceValue: 1,
	})
	clk.Advance(1 * time.Minute)
	rep := wrk.Tick()
	if rep.SnapshotErr != nil {
		t.Fatalf("snapshot error: %v", rep.SnapshotErr)
	}
	path := svc.SnapshotPath()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("snapshot file not created at %s: %v", path, err)
	}
}

func TestWorker_StartStopLifecycle(t *testing.T) {
	wrk, svc, clk := newTestWorker(t)
	wrk = New(svc, clk, 50*time.Millisecond)
	wrk.Start()
	wrk.Start() // idempotent
	// allow at least one tick to run
	time.Sleep(180 * time.Millisecond)
	wrk.Stop()
	wrk.Stop() // idempotent
}
