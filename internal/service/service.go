// Package service orchestrates the five-party Arctic-cargo workflow: cargo owner
// declarations, dispatcher slot allocation, monitoring-officer thresholds, chief
// officer cooling confirmations, and customs clearance. It enforces the business
// rules, concurrency boundaries, idempotency and failure-recovery flows.
package service

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"arcticcargoserver/internal/clock"
	"arcticcargoserver/internal/domain"
	"arcticcargoserver/internal/store"
)

// Service is the application orchestrator. It is safe for concurrent use because
// all mutation flows through the store's lock-protected methods.
type Service struct {
	store  *store.Store
	clock  clock.Clock
	nextID func() string
}

// New constructs a Service backed by the given store and clock.
func New(s *store.Store, c clock.Clock) *Service {
	return &Service{store: s, clock: c, nextID: randID}
}

// SetIDFunc injects an ID generator (used by tests for determinism).
func (svc *Service) SetIDFunc(f func() string) { svc.nextID = f }

func randID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// --- Cargo owner: declarations ---

// DeclareCargo validates and persists a cargo owner's declaration.
func (svc *Service) DeclareCargo(decl domain.CargoDeclaration) (domain.CargoDeclaration, error) {
	if err := decl.Validate(); err != nil {
		return domain.CargoDeclaration{}, err
	}
	if _, exists := svc.store.Cargo(decl.ID); exists {
		return domain.CargoDeclaration{}, fmt.Errorf("cargo %s already declared", decl.ID)
	}
	decl.Status = domain.CargoStatusDeclared
	if decl.DeclaredAt.IsZero() {
		decl.DeclaredAt = svc.clock.Now()
	}
	svc.store.SaveCargo(decl)
	return decl, nil
}

// Cargo returns a declaration by id.
func (svc *Service) Cargo(id string) (domain.CargoDeclaration, bool) {
	return svc.store.Cargo(id)
}

// --- Dispatcher: slot allocation with optimistic concurrency ---

// RegisterSlot registers a hold position.
func (svc *Service) RegisterSlot(slot domain.Slot) (domain.Slot, error) {
	if slot.ID == "" || slot.Section == "" {
		return domain.Slot{}, errors.New("slot: id and section required")
	}
	svc.store.SaveSlot(slot)
	return slot, nil
}

// Plan returns the current loading plan.
func (svc *Service) Plan() domain.LoadingPlan {
	return svc.store.Plan()
}

// AssignSlot applies a dispatcher's assignment under optimistic concurrency.
// On a version conflict it returns ErrConcurrencyConflict together with the
// latest plan so the caller can reconfirm.
func (svc *Service) AssignSlot(dispatcherID, slotID, cargoID string, expectedVersion int64) (domain.LoadingPlan, error) {
	cargos := svc.store.CargoMap()
	slots := svc.store.SlotMap()
	change := domain.AssignmentChange{
		DispatcherID: dispatcherID,
		SlotID:       slotID,
		CargoID:      cargoID,
		Cargos:       cargos,
		Slots:        slots,
	}
	now := svc.clock.Now()
	plan, err := svc.store.UpdatePlan(expectedVersion, func(p domain.LoadingPlan) (domain.LoadingPlan, error) {
		return p.Apply(change, now)
	})
	if err != nil {
		return plan, err
	}
	// advance the cargo lifecycle once berthed
	if c, ok := svc.store.Cargo(cargoID); ok && c.Status == domain.CargoStatusDeclared {
		c.Status = domain.CargoStatusSlotAssigned
		svc.store.SaveCargo(c)
	}
	return plan, nil
}

// --- Monitoring officer: per-cabinet thresholds and readings ---

// SetThreshold configures an independently monitored threshold for a cabinet.
func (svc *Service) SetThreshold(monitorID, sensorID, slotID, cargoID string, threshold domain.TemperatureRange) (domain.Sensor, error) {
	if err := threshold.Validate(); err != nil {
		return domain.Sensor{}, err
	}
	if monitorID == "" {
		return domain.Sensor{}, errors.New("monitoring officer id required")
	}
	sn, ok := svc.store.Sensor(sensorID)
	if !ok {
		sn = domain.NewSensor(sensorID, slotID, cargoID, threshold, svc.clock.Now())
	} else {
		sn.Threshold = threshold
		sn.SlotID = slotID
		sn.CargoID = cargoID
	}
	svc.store.SaveSensor(sn)
	return sn, nil
}

// MarkSensorOffline flags a sensor as offline (admin/test hook).
func (svc *Service) MarkSensorOffline(sensorID string) error {
	sn, ok := svc.store.Sensor(sensorID)
	if !ok {
		return fmt.Errorf("sensor %s not found", sensorID)
	}
	if err := sn.MarkOffline(svc.clock.Now()); err != nil {
		return err
	}
	svc.store.SaveSensor(sn)
	return nil
}

// SubmitReading records a primary reading and, on a threshold breach, opens an
// alarm. Returns the new alarm (if any). Submitting the same reading twice is
// idempotent: it does not produce a duplicate alarm within the breach window.
func (svc *Service) SubmitReading(monitorID, sensorID string, value float64, at time.Time) (domain.Alarm, bool, error) {
	sn, ok := svc.store.Sensor(sensorID)
	if !ok {
		return domain.Alarm{}, false, fmt.Errorf("sensor %s not found", sensorID)
	}
	reading := domain.TemperatureReading{
		SensorID: sensorID, SlotID: sn.SlotID, CargoID: sn.CargoID,
		Value: value, At: at, Source: domain.ReadingSourcePrimary,
	}
	_, breached, err := sn.RecordReading(reading, svc.clock.Now())
	if err != nil {
		return domain.Alarm{}, false, err
	}
	svc.store.AppendReading(reading)
	svc.store.SaveSensor(sn)
	if !breached {
		return domain.Alarm{}, false, nil
	}
	// idempotency: a repeat breach during the same excursion must not open a
	// second alarm. The excursion is still live while any prior alarm for this
	// cargo is active (open or escalated). Once that alarm is acknowledged or
	// resolved the excursion is closed, and a fresh breach opens a new alarm —
	// which then holds customs until it too is handled. IsActive is the same
	// notion the store uses to decide whether an alarm blocks clearance, so the
	// two cannot drift apart.
	for _, existing := range svc.store.Alarms() {
		if existing.CargoID == sn.CargoID && existing.IsActive() {
			return existing, false, nil
		}
	}
	alarm := domain.NewAlarm(svc.nextID(), sn.CargoID, sn.SlotID, svc.cargoType(sn.CargoID), at)
	svc.store.SaveAlarm(alarm)
	return alarm, true, nil
}

func (svc *Service) cargoType(cargoID string) domain.CargoType {
	if c, ok := svc.store.Cargo(cargoID); ok {
		return c.Type
	}
	return domain.CargoTypePhotovoltaic
}

// AckAlarm acknowledges an alarm (30-minute response). Returns an error if the
// alarm is no longer open (e.g. already escalated).
func (svc *Service) AckAlarm(alarmID, by string) error {
	a, ok := svc.store.Alarm(alarmID)
	if !ok {
		return fmt.Errorf("alarm %s not found", alarmID)
	}
	if err := a.Acknowledge(by, svc.clock.Now()); err != nil {
		return err
	}
	svc.store.SaveAlarm(a)
	return nil
}

// ResolveAlarm closes an acknowledged alarm once the deviation is corrected.
func (svc *Service) ResolveAlarm(alarmID string) error {
	a, ok := svc.store.Alarm(alarmID)
	if !ok {
		return fmt.Errorf("alarm %s not found", alarmID)
	}
	if err := a.Resolve(svc.clock.Now()); err != nil {
		return err
	}
	svc.store.SaveAlarm(a)
	return nil
}

// --- Chief officer: 6-hourly cooling confirmation ---

// ConfirmCooling records a chief officer's confirmation of a hold section.
func (svc *Service) ConfirmCooling(section, chiefOfficer string, operational bool) (domain.CoolingMachineStatus, error) {
	now := svc.clock.Now()
	c := domain.ConfirmCooling("cool-"+section, section, chiefOfficer, operational, now)
	if err := c.Validate(); err != nil {
		return domain.CoolingMachineStatus{}, err
	}
	svc.store.SaveCooling(c)
	return c, nil
}

// --- Slot adjustment requiring owner confirmation ---

// RequestSlotAdjustment creates a pending berth change. The cargo owner must
// confirm it before it takes effect on the loading plan.
func (svc *Service) RequestSlotAdjustment(cargoID, fromSlot, toSlot, reason, requestedBy string) (domain.SlotAdjustment, error) {
	c, ok := svc.store.Cargo(cargoID)
	if !ok {
		return domain.SlotAdjustment{}, fmt.Errorf("cargo %s not found", cargoID)
	}
	plan := svc.store.Plan()
	if cur, occupied := plan.Assignments[fromSlot]; !occupied || cur != cargoID {
		return domain.SlotAdjustment{}, fmt.Errorf("cargo %s is not currently in slot %s", cargoID, fromSlot)
	}
	adj := domain.SlotAdjustment{
		ID:          svc.nextID(),
		CargoID:     cargoID,
		OwnerID:     c.OwnerID,
		FromSlotID:  fromSlot,
		ToSlotID:    toSlot,
		Reason:      reason,
		Status:      domain.SlotAdjustmentPending,
		RequestedBy: requestedBy,
		RequestedAt: svc.clock.Now(),
	}
	svc.store.SaveAdjustment(adj)
	return adj, nil
}

// ConfirmSlotAdjustment applies the owner's written confirmation and executes the
// berth move on the loading plan. The move is two assignment edits (clear source,
// assign target) committed atomically under the plan's optimistic-concurrency lock.
func (svc *Service) ConfirmSlotAdjustment(adjustID, ownerID string) (domain.SlotAdjustment, error) {
	adj, ok := svc.store.Adjustment(adjustID)
	if !ok {
		return domain.SlotAdjustment{}, fmt.Errorf("adjustment %s not found", adjustID)
	}
	if adj.Status != domain.SlotAdjustmentPending {
		return adj, fmt.Errorf("adjustment %s not pending (status %s)", adjustID, adj.Status)
	}
	if adj.OwnerID != ownerID {
		return adj, fmt.Errorf("adjustment %s: owner %s may not confirm", adjustID, ownerID)
	}
	cargos := svc.store.CargoMap()
	slots := svc.store.SlotMap()
	now := svc.clock.Now()
	_, err := svc.store.UpdatePlan(svc.store.Plan().Version, func(p domain.LoadingPlan) (domain.LoadingPlan, error) {
		cleared, err := p.Apply(domain.AssignmentChange{
			DispatcherID: ownerID, SlotID: adj.FromSlotID, CargoID: "",
			Cargos: cargos, Slots: slots,
		}, now)
		if err != nil {
			return p, fmt.Errorf("clear source slot: %w", err)
		}
		moved, err := cleared.Apply(domain.AssignmentChange{
			DispatcherID: ownerID, SlotID: adj.ToSlotID, CargoID: adj.CargoID,
			Cargos: cargos, Slots: slots,
		}, now)
		if err != nil {
			return cleared, fmt.Errorf("assign target slot: %w", err)
		}
		return moved, nil
	})
	if err != nil {
		return adj, err
	}
	adj.Status = domain.SlotAdjustmentConfirmed
	adj.ConfirmedAt = now
	svc.store.SaveAdjustment(adj)
	return adj, nil
}

// --- Sensor recovery and continuity ---

// RecoverSensor backfills the offline gap from backup-recorder readings and
// verifies continuity. A gap exceeding 4 hours transfers the cargo to disputed
// status for offline appraisal; otherwise the freeze is lifted.
func (svc *Service) RecoverSensor(sensorID string, backupReadings []domain.TemperatureReading) (domain.BackfillResult, error) {
	sn, ok := svc.store.Sensor(sensorID)
	if !ok {
		return domain.BackfillResult{}, fmt.Errorf("sensor %s not found", sensorID)
	}
	now := svc.clock.Now()
	res, err := sn.RecoverFromBackup(backupReadings, now)
	if err != nil {
		return res, err
	}
	for i := range backupReadings {
		backupReadings[i].Source = domain.ReadingSourceBackup
		svc.store.AppendReading(backupReadings[i])
	}
	svc.store.SaveSensor(sn)
	if res.Disputed {
		if c, ok := svc.store.Cargo(sn.CargoID); ok {
			c.Status = domain.CargoStatusDisputed
			svc.store.SaveCargo(c)
		}
	}
	return res, nil
}

// --- Customs clearance ---

// ClearCustoms lets the destination-port specialist clear a cargo provided its
// temperature record is complete: no unresolved/escalated alarms, the sensor is
// online (not frozen or in backup), and at least one reading exists.
func (svc *Service) ClearCustoms(cargoID, specialistID string) (domain.CargoDeclaration, error) {
	if specialistID == "" {
		return domain.CargoDeclaration{}, errors.New("customs specialist id required")
	}
	c, ok := svc.store.Cargo(cargoID)
	if !ok {
		return domain.CargoDeclaration{}, fmt.Errorf("cargo %s not found", cargoID)
	}
	if c.Status == domain.CargoStatusDisputed {
		return c, fmt.Errorf("cargo %s is disputed; requires offline appraisal", cargoID)
	}
	if open := svc.store.OpenAlarmsForCargo(cargoID); len(open) > 0 {
		return c, fmt.Errorf("cargo %s has %d unresolved alarm(s)", cargoID, len(open))
	}
	if sn, ok := svc.store.SensorForCargo(cargoID); ok {
		if sn.Status != domain.SensorStatusOnline || sn.FrozenAcceptance {
			return c, fmt.Errorf("cargo %s sensor not online or acceptance frozen", cargoID)
		}
	}
	if len(svc.store.ReadingsForCargo(cargoID)) == 0 {
		return c, fmt.Errorf("cargo %s has no temperature record", cargoID)
	}
	// all pending adjustments for this cargo must be resolved
	for _, a := range svc.store.Adjustments() {
		if a.CargoID == cargoID && a.Status == domain.SlotAdjustmentPending {
			return c, fmt.Errorf("cargo %s has pending slot adjustment %s", cargoID, a.ID)
		}
	}
	c.Status = domain.CargoStatusCleared
	svc.store.SaveCargo(c)
	return c, nil
}

// TemperatureRecord returns the full reading history for a cargo.
func (svc *Service) TemperatureRecord(cargoID string) []domain.TemperatureReading {
	return svc.store.ReadingsForCargo(cargoID)
}

// --- Background worker hooks ---

// EscalateOverdue promotes every open, overdue alarm and returns those escalated.
func (svc *Service) EscalateOverdue() []domain.Alarm {
	now := svc.clock.Now()
	var escalated []domain.Alarm
	for _, a := range svc.store.Alarms() {
		if a.Escalate(now) {
			svc.store.SaveAlarm(a)
			escalated = append(escalated, a)
		}
	}
	return escalated
}

// CheckSensors runs the offline-failover policy across all sensors and returns
// those that just switched to the backup recorder.
func (svc *Service) CheckSensors() []domain.Sensor {
	now := svc.clock.Now()
	var switched []domain.Sensor
	for _, sn := range svc.store.Sensors() {
		if sn.CheckOffline(now) {
			svc.store.SaveSensor(sn)
			switched = append(switched, sn)
		}
	}
	return switched
}

// OverdueCooling returns hold sections whose 6-hourly confirmation is overdue.
func (svc *Service) OverdueCooling() []domain.CoolingMachineStatus {
	now := svc.clock.Now()
	var out []domain.CoolingMachineStatus
	for _, c := range svc.store.Coolings() {
		if c.IsOverdue(now) {
			out = append(out, c)
		}
	}
	return out
}

// Snapshot persists the full state for crash recovery.
func (svc *Service) Snapshot() error { return svc.store.Snapshot() }

// Load restores state from the snapshot file.
func (svc *Service) Load() error { return svc.store.Load() }

// CargoList returns all declarations.
func (svc *Service) CargoList() []domain.CargoDeclaration { return svc.store.Cargos() }

// Slots returns all registered slots.
func (svc *Service) Slots() []domain.Slot { return svc.store.Slots() }

// Sensor returns a sensor by id.
func (svc *Service) Sensor(id string) (domain.Sensor, bool) { return svc.store.Sensor(id) }

// Alarms returns all alarms.
func (svc *Service) Alarms() []domain.Alarm { return svc.store.Alarms() }

// SnapshotPath returns the configured snapshot file path (used by tests).
func (svc *Service) SnapshotPath() string { return svc.store.SnapshotPath() }

// Alarm returns a single alarm by id (used by tests/observability).
func (svc *Service) Alarm(id string) (domain.Alarm, bool) { return svc.store.Alarm(id) }
