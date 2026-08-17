package domain

import (
	"testing"
	"time"
)

func TestCargoDeclaration_Validate(t *testing.T) {
	t0 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	good := CargoDeclaration{
		ID: "c1", OwnerID: "owner1", Type: CargoTypeEnergyStorage,
		RequestedRange: TemperatureRange{Min: 6, Max: 14}, InsuranceValue: 1000, DeclaredAt: t0,
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("expected valid battery cargo, got %v", err)
	}
	// battery cargo requesting a range outside the regulated 5–15 °C envelope
	badRange := good
	badRange.RequestedRange = TemperatureRange{Min: 0, Max: 10}
	if err := badRange.Validate(); err == nil {
		t.Fatal("expected error for battery range outside regulated envelope")
	}
	// unknown type
	badType := good
	badType.Type = "unknown"
	if err := badType.Validate(); err == nil {
		t.Fatal("expected error for unknown cargo type")
	}
	// missing owner
	noOwner := good
	noOwner.OwnerID = ""
	if err := noOwner.Validate(); err == nil {
		t.Fatal("expected error for missing owner")
	}
	// negative insurance
	negIns := good
	negIns.InsuranceValue = -1
	if err := negIns.Validate(); err == nil {
		t.Fatal("expected error for negative insurance")
	}
}

func TestTemperatureRange_Contains(t *testing.T) {
	r := TemperatureRange{Min: 5, Max: 15}
	if !r.Contains(5) || !r.Contains(15) || !r.Contains(10) {
		t.Fatal("inclusivity check failed")
	}
	if r.Contains(4.99) || r.Contains(15.01) {
		t.Fatal("out-of-range values should not be contained")
	}
}

func TestLoadingPlan_BatteryMustBeNearCooler(t *testing.T) {
	now := time.Now()
	cargos := map[string]CargoDeclaration{"bat": {ID: "bat", Type: CargoTypePowerBattery}}
	slots := map[string]Slot{
		"cool": {ID: "cool", Section: "A", NearCooler: true},
		"away": {ID: "away", Section: "A", NearCooler: false},
	}
	plan := NewPlan(now)
	if _, err := plan.Apply(AssignmentChange{SlotID: "away", CargoID: "bat", Cargos: cargos, Slots: slots}, now); err == nil {
		t.Fatal("expected battery not-near-cooler to be rejected")
	}
	p, err := plan.Apply(AssignmentChange{SlotID: "cool", CargoID: "bat", Cargos: cargos, Slots: slots}, now)
	if err != nil {
		t.Fatalf("expected assignment near cooler to succeed, got %v", err)
	}
	if p.Assignments["cool"] != "bat" {
		t.Fatal("assignment not recorded")
	}
	if p.Version != 1 {
		t.Fatalf("expected version 1, got %d", p.Version)
	}
}

func TestLoadingPlan_BatteryPVSectionIsolation(t *testing.T) {
	now := time.Now()
	cargos := map[string]CargoDeclaration{
		"bat": {ID: "bat", Type: CargoTypeEnergyStorage},
		"pv":  {ID: "pv", Type: CargoTypePhotovoltaic},
	}
	slots := map[string]Slot{
		"a1": {ID: "a1", Section: "A", NearCooler: true},
		"a2": {ID: "a2", Section: "A", NearCooler: true},
		"b1": {ID: "b1", Section: "B", NearCooler: false},
	}
	plan := NewPlan(now)
	plan, _ = plan.Apply(AssignmentChange{SlotID: "a1", CargoID: "bat", Cargos: cargos, Slots: slots}, now)
	// PV in the same section A must be rejected (隔舱 rule)
	if _, err := plan.Apply(AssignmentChange{SlotID: "a2", CargoID: "pv", Cargos: cargos, Slots: slots}, now); err == nil {
		t.Fatal("expected PV in same section as battery to be rejected")
	}
	// PV in a different section B is allowed (PV does not require near-cooler)
	p2, err := plan.Apply(AssignmentChange{SlotID: "b1", CargoID: "pv", Cargos: cargos, Slots: slots}, now)
	if err != nil {
		t.Fatalf("expected PV in different section to succeed, got %v", err)
	}
	if p2.Assignments["b1"] != "pv" {
		t.Fatal("PV assignment not recorded")
	}
}

func TestLoadingPlan_RejectOccupiedSlot(t *testing.T) {
	now := time.Now()
	cargos := map[string]CargoDeclaration{
		"bat":  {ID: "bat", Type: CargoTypePowerBattery},
		"bat2": {ID: "bat2", Type: CargoTypePowerBattery},
	}
	slots := map[string]Slot{"s1": {ID: "s1", Section: "A", NearCooler: true}}
	plan := NewPlan(now)
	plan, _ = plan.Apply(AssignmentChange{SlotID: "s1", CargoID: "bat", Cargos: cargos, Slots: slots}, now)
	// overwriting slot s1 with a different cargo must fail; a confirmed adjustment is required.
	if _, err := plan.Apply(AssignmentChange{SlotID: "s1", CargoID: "bat2", Cargos: cargos, Slots: slots}, now); err == nil {
		t.Fatal("expected overwrite of occupied slot to be rejected")
	}
}

func TestAlarm_Level3ForBatteryAndAck(t *testing.T) {
	t0 := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	a := NewAlarm("alm1", "c1", "s1", CargoTypePowerBattery, t0)
	if a.Level != AlarmLevel3 {
		t.Fatalf("expected level 3 for battery, got %d", a.Level)
	}
	if a.Status != AlarmStatusOpen {
		t.Fatal("new alarm should be open")
	}
	if !a.Deadline.Equal(t0.Add(30 * time.Minute)) {
		t.Fatalf("deadline should be t0+30m, got %v", a.Deadline)
	}
	if err := a.Acknowledge("monitor1", t0.Add(5*time.Minute)); err != nil {
		t.Fatalf("ack failed: %v", err)
	}
	if a.Status != AlarmStatusAcked {
		t.Fatal("alarm should be acknowledged")
	}
	// acknowledging twice should fail
	if err := a.Acknowledge("monitor1", t0.Add(6*time.Minute)); err == nil {
		t.Fatal("expected error acknowledging twice")
	}
}

func TestAlarm_EscalateWhenOverdue(t *testing.T) {
	t0 := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	a := NewAlarm("alm2", "c1", "s1", CargoTypePhotovoltaic, t0)
	if a.Escalate(t0.Add(15 * time.Minute)) {
		t.Fatal("should not escalate before deadline")
	}
	if !a.Escalate(t0.Add(31 * time.Minute)) {
		t.Fatal("should escalate after deadline")
	}
	if a.Status != AlarmStatusEscalated || !a.OwnerNotified {
		t.Fatal("alarm should be escalated and owner notified")
	}
	// a second escalate call is a no-op
	if a.Escalate(t0.Add(40 * time.Minute)) {
		t.Fatal("escalate should be idempotent")
	}
}

func TestSensor_OfflineBackupSwitch(t *testing.T) {
	t0 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	sn := NewSensor("s1", "slot1", "c1", TemperatureRange{Min: 5, Max: 15}, t0)
	if err := sn.MarkOffline(t0); err != nil {
		t.Fatal(err)
	}
	// before 2h: no failover
	if sn.CheckOffline(t0.Add(1 * time.Hour)) {
		t.Fatal("should not switch to backup before 2h")
	}
	if sn.Status != SensorStatusOffline {
		t.Fatalf("expected offline, got %s", sn.Status)
	}
	// after 2h: switch to backup and freeze
	if !sn.CheckOffline(t0.Add(2*time.Hour + time.Minute)) {
		t.Fatal("should switch to backup after 2h")
	}
	if sn.Status != SensorStatusBackup || !sn.FrozenAcceptance {
		t.Fatalf("expected backup+frozen, got %s frozen=%v", sn.Status, sn.FrozenAcceptance)
	}
}

func TestSensor_RecoverWithinTolerance(t *testing.T) {
	t0 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	sn := NewSensor("s1", "slot1", "c1", TemperatureRange{Min: 5, Max: 15}, t0)
	_ = sn.MarkOffline(t0)
	_ = sn.CheckOffline(t0.Add(2 * time.Hour)) // switch to backup
	readings := []TemperatureReading{
		{SensorID: "s1", At: t0.Add(30 * time.Minute), Value: 10},
		{SensorID: "s1", At: t0.Add(90 * time.Minute), Value: 11},
	}
	res, err := sn.RecoverFromBackup(readings, t0.Add(2*time.Hour+5*time.Minute))
	if err != nil {
		t.Fatalf("recover failed: %v", err)
	}
	if res.Disputed || !res.FrozenLifted {
		t.Fatalf("expected freeze lifted, not disputed; disputed=%v lifted=%v", res.Disputed, res.FrozenLifted)
	}
	if sn.Status != SensorStatusOnline || sn.FrozenAcceptance {
		t.Fatal("sensor should be online with acceptance unfrozen")
	}
}

func TestSensor_RecoverDisputedWhenGapExceeds4h(t *testing.T) {
	t0 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	sn := NewSensor("s1", "slot1", "c1", TemperatureRange{Min: 5, Max: 15}, t0)
	_ = sn.MarkOffline(t0)
	_ = sn.CheckOffline(t0.Add(2 * time.Hour))
	recoverAt := t0.Add(5 * time.Hour) // gap > 4h
	readings := []TemperatureReading{
		{SensorID: "s1", At: t0.Add(1 * time.Hour), Value: 10},
		{SensorID: "s1", At: t0.Add(3 * time.Hour), Value: 12},
		{SensorID: "s1", At: t0.Add(4*time.Hour + 30*time.Minute), Value: 9},
	}
	res, err := sn.RecoverFromBackup(readings, recoverAt)
	if err != nil {
		t.Fatalf("recover failed: %v", err)
	}
	if !res.Disputed {
		t.Fatal("expected disputed for gap > 4h")
	}
	if res.FrozenLifted {
		t.Fatal("freeze should remain for disputed cargo")
	}
	if sn.Status != SensorStatusBackup {
		t.Fatalf("sensor should remain in backup, got %s", sn.Status)
	}
}

func TestSensor_RecoverRejectsBadReadings(t *testing.T) {
	t0 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	sn := NewSensor("s1", "slot1", "c1", TemperatureRange{Min: 5, Max: 15}, t0)
	_ = sn.MarkOffline(t0)
	_ = sn.CheckOffline(t0.Add(2 * time.Hour))
	// readings not ascending
	bad := []TemperatureReading{
		{SensorID: "s1", At: t0.Add(2 * time.Hour), Value: 10},
		{SensorID: "s1", At: t0.Add(1 * time.Hour), Value: 11},
	}
	if _, err := sn.RecoverFromBackup(bad, t0.Add(2*time.Hour+5*time.Minute)); err == nil {
		t.Fatal("expected error for non-ascending readings")
	}
	// reading from another sensor
	wrong := []TemperatureReading{{SensorID: "other", At: t0.Add(1 * time.Hour), Value: 10}}
	if _, err := sn.RecoverFromBackup(wrong, t0.Add(2*time.Hour+5*time.Minute)); err == nil {
		t.Fatal("expected error for foreign sensor reading")
	}
}

func TestCoolingConfirm_Cadence(t *testing.T) {
	t0 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	c := ConfirmCooling("cool-A", "A", "chief1", true, t0)
	if !c.NextCheckDue.Equal(t0.Add(6 * time.Hour)) {
		t.Fatalf("expected next check at t0+6h, got %v", c.NextCheckDue)
	}
	if c.IsOverdue(t0.Add(5 * time.Hour)) {
		t.Fatal("should not be overdue before 6h")
	}
	if !c.IsOverdue(t0.Add(6 * time.Hour)) {
		t.Fatal("should be overdue at 6h")
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("valid cooling status rejected: %v", err)
	}
	if err := (ConfirmCooling("", "A", "", true, t0)).Validate(); err == nil {
		t.Fatal("expected validation error for missing chief officer")
	}
}
