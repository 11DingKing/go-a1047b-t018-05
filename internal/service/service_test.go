package service

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"arcticcargoserver/internal/clock"
	"arcticcargoserver/internal/domain"
	"arcticcargoserver/internal/store"
)

func newTestService(t *testing.T) (*Service, *clock.Fake, *int) {
	t.Helper()
	clk := clock.NewFake(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC))
	st := store.New(filepath.Join(t.TempDir(), "state.json"))
	svc := New(st, clk)
	counter := 0
	svc.SetIDFunc(func() string {
		counter++
		return idFor(counter)
	})
	return svc, clk, &counter
}

func idFor(n int) string {
	return "id-" + timeDuran(n)
}

func timeDuran(n int) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{digits[n%10]}, b...)
		n /= 10
	}
	return string(b)
}

func seedBatteryCargo(t *testing.T, svc *Service, id, owner string) domain.CargoDeclaration {
	t.Helper()
	decl, err := svc.DeclareCargo(domain.CargoDeclaration{
		ID: id, OwnerID: owner, Type: domain.CargoTypeEnergyStorage,
		RequestedRange: domain.TemperatureRange{Min: 6, Max: 14},
		InsuranceValue: 5000,
	})
	if err != nil {
		t.Fatalf("declare: %v", err)
	}
	return decl
}

func TestService_DeclareAssignAndClear(t *testing.T) {
	svc, clk, _ := newTestService(t)
	c := seedBatteryCargo(t, svc, "c1", "owner1")
	if c.Status != domain.CargoStatusDeclared {
		t.Fatalf("expected declared, got %s", c.Status)
	}
	if _, err := svc.RegisterSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetThreshold("mon1", "sn1", "s1", "c1", domain.TemperatureRange{Min: 5, Max: 15}); err != nil {
		t.Fatal(err)
	}
	plan, err := svc.AssignSlot("disp1", "s1", "c1", 0)
	if err != nil {
		t.Fatalf("assign: %v", err)
	}
	if plan.Assignments["s1"] != "c1" || plan.Version != 1 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if got, _ := svc.Cargo("c1"); got.Status != domain.CargoStatusSlotAssigned {
		t.Fatalf("cargo status should advance to slot_assigned, got %s", got.Status)
	}
	// in-range reading: no alarm
	clk.Advance(1 * time.Hour)
	if _, created, err := svc.SubmitReading("mon1", "sn1", 10, clk.Now()); err != nil || created {
		t.Fatalf("expected no alarm for in-range reading, got created=%v err=%v", created, err)
	}
	// customs clearance: complete record, no alarms
	cleared, err := svc.ClearCustoms("c1", "customs1")
	if err != nil {
		t.Fatalf("clear customs: %v", err)
	}
	if cleared.Status != domain.CargoStatusCleared {
		t.Fatalf("expected cleared, got %s", cleared.Status)
	}
}

func TestService_AssignSlot_ConcurrencyConflict(t *testing.T) {
	svc, _, _ := newTestService(t)
	seedBatteryCargo(t, svc, "c1", "owner1")
	seedBatteryCargo(t, svc, "c2", "owner2")
	svc.RegisterSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true})
	svc.RegisterSlot(domain.Slot{ID: "s2", Section: "B", NearCooler: true})

	// dispatcher A reads the plan at version 0
	v0 := svc.Plan().Version
	// dispatcher B commits first, advancing to version 1
	if _, err := svc.AssignSlot("dispB", "s2", "c2", v0); err != nil {
		t.Fatalf("dispB assign: %v", err)
	}
	// dispatcher A commits with the stale version 0 -> conflict
	plan, err := svc.AssignSlot("dispA", "s1", "c1", v0)
	if !errors.Is(err, domain.ErrConcurrencyConflict) {
		t.Fatalf("expected concurrency conflict, got err=%v", err)
	}
	if plan.Version != 1 {
		t.Fatalf("conflict should return latest plan v1, got %d", plan.Version)
	}
	// dispatcher A reconfirms against the latest version and succeeds
	if _, err := svc.AssignSlot("dispA", "s1", "c1", svc.Plan().Version); err != nil {
		t.Fatalf("reconfirm assign: %v", err)
	}
}

func TestService_AssignSlot_RuleViolations(t *testing.T) {
	svc, _, _ := newTestService(t)
	seedBatteryCargo(t, svc, "c1", "owner1")
	seedBatteryCargo(t, svc, "pv1", "owner2")
	svc.RegisterSlot(domain.Slot{ID: "away", Section: "A", NearCooler: false})
	svc.RegisterSlot(domain.Slot{ID: "cool", Section: "A", NearCooler: true})
	// battery must be near cooler
	if _, err := svc.AssignSlot("disp", "away", "c1", 0); err == nil {
		t.Fatal("expected battery-near-cooler rejection")
	}
	// assign battery to cooler slot
	if _, err := svc.AssignSlot("disp", "cool", "c1", 0); err != nil {
		t.Fatalf("assign battery near cooler: %v", err)
	}
	// PV into same section A as battery must be rejected (隔舱)
	if _, err := svc.AssignSlot("disp", "away", "pv1", svc.Plan().Version); err == nil {
		t.Fatal("expected PV/battery section isolation rejection")
	}
}

func TestService_AlarmTriggeredOnDeviation(t *testing.T) {
	svc, clk, _ := newTestService(t)
	seedBatteryCargo(t, svc, "c1", "owner1")
	svc.RegisterSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true})
	svc.SetThreshold("mon1", "sn1", "s1", "c1", domain.TemperatureRange{Min: 5, Max: 15})
	svc.AssignSlot("disp", "s1", "c1", 0)
	// 16 °C breaches 5–15: battery deviation -> level 3 alarm
	alarm, created, err := svc.SubmitReading("mon1", "sn1", 16, clk.Now())
	if err != nil || !created {
		t.Fatalf("expected alarm created, got created=%v err=%v", created, err)
	}
	if alarm.Level != domain.AlarmLevel3 {
		t.Fatalf("expected level 3, got %d", alarm.Level)
	}
	// duplicate breach within the open window must not create a second alarm (idempotency)
	_, created2, err := svc.SubmitReading("mon1", "sn1", 17, clk.Now())
	if err != nil || created2 {
		t.Fatalf("expected no duplicate alarm, got created=%v err=%v", created2, err)
	}
	if len(svc.store.Alarms()) != 1 {
		t.Fatalf("expected exactly 1 alarm, got %d", len(svc.store.Alarms()))
	}
}

func TestService_AckAlarmResolvesAndAllowsClear(t *testing.T) {
	svc, clk, _ := newTestService(t)
	seedBatteryCargo(t, svc, "c1", "owner1")
	svc.RegisterSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true})
	svc.SetThreshold("mon1", "sn1", "s1", "c1", domain.TemperatureRange{Min: 5, Max: 15})
	svc.AssignSlot("disp", "s1", "c1", 0)
	alarm, _, _ := svc.SubmitReading("mon1", "sn1", 16, clk.Now())
	// customs blocked while alarm open
	if _, err := svc.ClearCustoms("c1", "customs1"); err == nil {
		t.Fatal("expected customs blocked by open alarm")
	}
	if err := svc.AckAlarm(alarm.ID, "monitor1"); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if err := svc.ResolveAlarm(alarm.ID); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	// submit an in-range reading to establish a complete record
	if _, _, err := svc.SubmitReading("mon1", "sn1", 10, clk.Now()); err != nil {
		t.Fatalf("reading: %v", err)
	}
	if _, err := svc.ClearCustoms("c1", "customs1"); err != nil {
		t.Fatalf("clear after resolve: %v", err)
	}
}

func TestService_SlotAdjustment_RequiresOwnerConfirm(t *testing.T) {
	svc, clk, _ := newTestService(t)
	seedBatteryCargo(t, svc, "c1", "owner1")
	svc.RegisterSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true})
	svc.RegisterSlot(domain.Slot{ID: "s2", Section: "A", NearCooler: true})
	svc.AssignSlot("disp", "s1", "c1", 0)
	// request a move; it must remain pending and not affect the plan
	adj, err := svc.RequestSlotAdjustment("c1", "s1", "s2", "rebalance", "disp1")
	if err != nil {
		t.Fatalf("request adjustment: %v", err)
	}
	if adj.Status != domain.SlotAdjustmentPending {
		t.Fatalf("expected pending, got %s", adj.Status)
	}
	if svc.Plan().Assignments["s1"] != "c1" || svc.Plan().Assignments["s2"] != "" {
		t.Fatal("plan should be unchanged before owner confirmation")
	}
	// a non-owner may not confirm
	if _, err := svc.ConfirmSlotAdjustment(adj.ID, "intruder"); err == nil {
		t.Fatal("expected error confirming with wrong owner")
	}
	// the owner confirms; the move takes effect
	clk.Advance(1 * time.Hour)
	confirmed, err := svc.ConfirmSlotAdjustment(adj.ID, "owner1")
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if confirmed.Status != domain.SlotAdjustmentConfirmed {
		t.Fatalf("expected confirmed, got %s", confirmed.Status)
	}
	plan := svc.Plan()
	if plan.Assignments["s1"] != "" || plan.Assignments["s2"] != "c1" {
		t.Fatalf("plan should reflect the move: %+v", plan.Assignments)
	}
}

func TestService_SensorRecover_WithinTolerance(t *testing.T) {
	svc, clk, _ := newTestService(t)
	seedBatteryCargo(t, svc, "c1", "owner1")
	svc.RegisterSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true})
	svc.SetThreshold("mon1", "sn1", "s1", "c1", domain.TemperatureRange{Min: 5, Max: 15})
	svc.AssignSlot("disp", "s1", "c1", 0)
	// sensor goes offline; after 2h the worker switches to backup and freezes
	if err := svc.MarkSensorOffline("sn1"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2*time.Hour + time.Minute)
	switched := svc.CheckSensors()
	if len(switched) != 1 {
		t.Fatalf("expected 1 sensor switched to backup, got %d", len(switched))
	}
	sn, _ := svc.store.Sensor("sn1")
	if !sn.FrozenAcceptance || sn.Status != domain.SensorStatusBackup {
		t.Fatalf("expected frozen backup sensor, got %s frozen=%v", sn.Status, sn.FrozenAcceptance)
	}
	// recover with backup readings covering a 3h gap (< 4h tolerance)
	readings := []domain.TemperatureReading{
		{SensorID: "sn1", At: clk.Now().Add(-2 * time.Hour), Value: 9},
		{SensorID: "sn1", At: clk.Now().Add(-30 * time.Minute), Value: 11},
	}
	res, err := svc.RecoverSensor("sn1", readings)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if res.Disputed || !res.FrozenLifted {
		t.Fatalf("expected freeze lifted, got disputed=%v lifted=%v", res.Disputed, res.FrozenLifted)
	}
	// customs blocked while... now should be allowed after an in-range primary reading
	if _, _, err := svc.SubmitReading("mon1", "sn1", 10, clk.Now()); err != nil {
		t.Fatalf("post-recover reading: %v", err)
	}
	if _, err := svc.ClearCustoms("c1", "customs1"); err != nil {
		t.Fatalf("clear after recover: %v", err)
	}
}

func TestService_SensorRecover_DisputedTransfersCargo(t *testing.T) {
	svc, clk, _ := newTestService(t)
	seedBatteryCargo(t, svc, "c1", "owner1")
	svc.RegisterSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true})
	svc.SetThreshold("mon1", "sn1", "s1", "c1", domain.TemperatureRange{Min: 5, Max: 15})
	svc.AssignSlot("disp", "s1", "c1", 0)
	svc.MarkSensorOffline("sn1")
	clk.Advance(5 * time.Hour) // gap > 4h
	svc.CheckSensors()
	readings := []domain.TemperatureReading{
		{SensorID: "sn1", At: clk.Now().Add(-4 * time.Hour), Value: 9},
		{SensorID: "sn1", At: clk.Now().Add(-1 * time.Hour), Value: 10},
	}
	res, err := svc.RecoverSensor("sn1", readings)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if !res.Disputed {
		t.Fatal("expected disputed for gap > 4h")
	}
	c, _ := svc.Cargo("c1")
	if c.Status != domain.CargoStatusDisputed {
		t.Fatalf("expected cargo disputed, got %s", c.Status)
	}
	// disputed cargo cannot be cleared at the destination port
	if _, err := svc.ClearCustoms("c1", "customs1"); err == nil {
		t.Fatal("expected customs to reject disputed cargo")
	}
}

func TestService_CoolingConfirmationAndOverdue(t *testing.T) {
	svc, clk, _ := newTestService(t)
	c, err := svc.ConfirmCooling("A", "chief1", true)
	if err != nil {
		t.Fatalf("confirm cooling: %v", err)
	}
	if !c.Operational || c.ConfirmedBy != "chief1" {
		t.Fatalf("unexpected cooling status: %+v", c)
	}
	if len(svc.OverdueCooling()) != 0 {
		t.Fatal("cooling should not be overdue immediately")
	}
	clk.Advance(6 * time.Hour)
	if len(svc.OverdueCooling()) != 1 {
		t.Fatalf("expected 1 overdue cooling section, got %d", len(svc.OverdueCooling()))
	}
}

func TestService_SnapshotAndRecover(t *testing.T) {
	svc, clk, _ := newTestService(t)
	seedBatteryCargo(t, svc, "c1", "owner1")
	svc.RegisterSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true})
	svc.SetThreshold("mon1", "sn1", "s1", "c1", domain.TemperatureRange{Min: 5, Max: 15})
	svc.AssignSlot("disp", "s1", "c1", 0)
	if err := svc.Snapshot(); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	// simulate a restart: a new service over the same snapshot path recovers state
	clk2 := clock.NewFake(clk.Now())
	st2 := store.New(svc.store.SnapshotPath())
	svc2 := New(st2, clk2)
	if err := svc2.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	c, ok := svc2.Cargo("c1")
	if !ok {
		t.Fatal("cargo not recovered after snapshot")
	}
	if c.OwnerID != "owner1" {
		t.Fatalf("recovered cargo owner mismatch: %s", c.OwnerID)
	}
	if svc2.Plan().Assignments["s1"] != "c1" {
		t.Fatal("plan not recovered after snapshot")
	}
}

func TestService_ConcurrentAssignmentsDifferentSlots(t *testing.T) {
	svc, _, _ := newTestService(t)
	seedBatteryCargo(t, svc, "c1", "owner1")
	seedBatteryCargo(t, svc, "c2", "owner2")
	svc.RegisterSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true})
	svc.RegisterSlot(domain.Slot{ID: "s2", Section: "B", NearCooler: true})
	var wg sync.WaitGroup
	wg.Add(2)
	var err1, err2 error
	go func() { defer wg.Done(); _, err1 = svc.AssignSlot("d1", "s1", "c1", 0) }()
	go func() { defer wg.Done(); _, err2 = svc.AssignSlot("d2", "s2", "c2", 0) }()
	wg.Wait()
	// exactly one of the two concurrent commits at version 0 must conflict
	if (err1 == nil) == (err2 == nil) {
		t.Fatalf("expected exactly one to succeed, got err1=%v err2=%v", err1, err2)
	}
	// both cargos should ultimately be assignable to distinct slots
	v := svc.Plan().Version
	if err1 != nil {
		_, err1 = svc.AssignSlot("d1", "s1", "c1", v)
	}
	if err2 != nil {
		_, err2 = svc.AssignSlot("d2", "s2", "c2", svc.Plan().Version)
	}
	if err1 != nil || err2 != nil {
		t.Fatalf("reconfirm failed: err1=%v err2=%v", err1, err2)
	}
	plan := svc.Plan()
	if plan.Assignments["s1"] != "c1" || plan.Assignments["s2"] != "c2" {
		t.Fatalf("final plan wrong: %+v", plan.Assignments)
	}
}
