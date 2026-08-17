// Package store is a concurrency-safe, file-backed in-memory repository for all
// aggregates. It supports snapshot persistence and recovery so the service can
// restart without losing voyage state.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"arcticcargoserver/internal/domain"
)

// Store holds all aggregates in memory behind a read/write lock and can persist
// a JSON snapshot for crash recovery.
type Store struct {
	mu       sync.RWMutex
	snapshot string

	cargos   map[string]domain.CargoDeclaration
	slots    map[string]domain.Slot
	plan     domain.LoadingPlan
	alarms   map[string]domain.Alarm
	sensors  map[string]domain.Sensor
	readings []domain.TemperatureReading
	cooling  map[string]domain.CoolingMachineStatus
	adjusts  map[string]domain.SlotAdjustment
}

// New returns an empty store. snapshot is the file path used by Snapshot/Load.
func New(snapshot string) *Store {
	return &Store{
		snapshot: snapshot,
		cargos:   make(map[string]domain.CargoDeclaration),
		slots:    make(map[string]domain.Slot),
		plan:     domain.NewPlan(time.Now()),
		alarms:   make(map[string]domain.Alarm),
		sensors:  make(map[string]domain.Sensor),
		cooling:  make(map[string]domain.CoolingMachineStatus),
		adjusts:  make(map[string]domain.SlotAdjustment),
	}
}

// --- Cargo ---

func (s *Store) SaveCargo(c domain.CargoDeclaration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cargos[c.ID] = c
}

func (s *Store) Cargo(id string) (domain.CargoDeclaration, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.cargos[id]
	return c, ok
}

func (s *Store) Cargos() []domain.CargoDeclaration {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]domain.CargoDeclaration, 0, len(s.cargos))
	for _, c := range s.cargos {
		out = append(out, c)
	}
	return out
}

func (s *Store) CargoMap() map[string]domain.CargoDeclaration {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]domain.CargoDeclaration, len(s.cargos))
	for k, v := range s.cargos {
		out[k] = v
	}
	return out
}

// --- Slot ---

func (s *Store) SaveSlot(slot domain.Slot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.slots[slot.ID] = slot
}

func (s *Store) Slot(id string) (domain.Slot, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	slot, ok := s.slots[id]
	return slot, ok
}

func (s *Store) Slots() []domain.Slot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]domain.Slot, 0, len(s.slots))
	for _, sl := range s.slots {
		out = append(out, sl)
	}
	return out
}

func (s *Store) SlotMap() map[string]domain.Slot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]domain.Slot, len(s.slots))
	for k, v := range s.slots {
		out[k] = v
	}
	return out
}

// --- Plan ---

func (s *Store) Plan() domain.LoadingPlan {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clonePlan(s.plan)
}

// SetPlan replaces the current plan (used by tests and confirmed adjustments).
func (s *Store) SetPlan(p domain.LoadingPlan) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plan = clonePlan(p)
}

// UpdatePlan atomically checks the optimistic-concurrency version and, if it
// matches, applies fn to produce the next plan. On a version mismatch it returns
// the latest plan and ErrConcurrencyConflict so the caller can reconfirm.
func (s *Store) UpdatePlan(expectedVersion int64, fn func(domain.LoadingPlan) (domain.LoadingPlan, error)) (domain.LoadingPlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if expectedVersion != s.plan.Version {
		return clonePlan(s.plan), domain.ErrConcurrencyConflict
	}
	next, err := fn(clonePlan(s.plan))
	if err != nil {
		return clonePlan(s.plan), err
	}
	s.plan = clonePlan(next)
	return clonePlan(s.plan), nil
}

// --- Alarm ---

func (s *Store) SaveAlarm(a domain.Alarm) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alarms[a.ID] = a
}

func (s *Store) Alarm(id string) (domain.Alarm, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.alarms[id]
	return a, ok
}

func (s *Store) Alarms() []domain.Alarm {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]domain.Alarm, 0, len(s.alarms))
	for _, a := range s.alarms {
		out = append(out, a)
	}
	return out
}

func (s *Store) OpenAlarmsForCargo(cargoID string) []domain.Alarm {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []domain.Alarm
	for _, a := range s.alarms {
		if a.CargoID == cargoID && (a.Status == domain.AlarmStatusOpen || a.Status == domain.AlarmStatusEscalated) {
			out = append(out, a)
		}
	}
	return out
}

// --- Sensor ---

func (s *Store) SaveSensor(sn domain.Sensor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sensors[sn.ID] = sn
}

func (s *Store) Sensor(id string) (domain.Sensor, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sn, ok := s.sensors[id]
	return sn, ok
}

func (s *Store) Sensors() []domain.Sensor {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]domain.Sensor, 0, len(s.sensors))
	for _, sn := range s.sensors {
		out = append(out, sn)
	}
	return out
}

func (s *Store) SensorForCargo(cargoID string) (domain.Sensor, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sn := range s.sensors {
		if sn.CargoID == cargoID {
			return sn, true
		}
	}
	return domain.Sensor{}, false
}

// --- Readings ---

func (s *Store) AppendReading(r domain.TemperatureReading) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readings = append(s.readings, r)
}

func (s *Store) Readings() []domain.TemperatureReading {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]domain.TemperatureReading(nil), s.readings...)
}

func (s *Store) ReadingsForCargo(cargoID string) []domain.TemperatureReading {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []domain.TemperatureReading
	for _, r := range s.readings {
		if r.CargoID == cargoID {
			out = append(out, r)
		}
	}
	return out
}

// --- Cooling ---

func (s *Store) SaveCooling(c domain.CoolingMachineStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cooling[c.Section] = c
}

func (s *Store) Cooling(section string) (domain.CoolingMachineStatus, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.cooling[section]
	return c, ok
}

func (s *Store) Coolings() []domain.CoolingMachineStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]domain.CoolingMachineStatus, 0, len(s.cooling))
	for _, c := range s.cooling {
		out = append(out, c)
	}
	return out
}

// --- Adjustments ---

func (s *Store) SaveAdjustment(a domain.SlotAdjustment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.adjusts[a.ID] = a
}

func (s *Store) Adjustment(id string) (domain.SlotAdjustment, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.adjusts[id]
	return a, ok
}

func (s *Store) Adjustments() []domain.SlotAdjustment {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]domain.SlotAdjustment, 0, len(s.adjusts))
	for _, a := range s.adjusts {
		out = append(out, a)
	}
	return out
}

// --- Snapshot / Load ---

type snapshotData struct {
	Cargos   map[string]domain.CargoDeclaration     `json:"cargos"`
	Slots    map[string]domain.Slot                 `json:"slots"`
	Plan     domain.LoadingPlan                     `json:"plan"`
	Alarms   map[string]domain.Alarm                `json:"alarms"`
	Sensors  map[string]domain.Sensor               `json:"sensors"`
	Readings []domain.TemperatureReading            `json:"readings"`
	Cooling  map[string]domain.CoolingMachineStatus `json:"cooling"`
	Adjusts  map[string]domain.SlotAdjustment       `json:"adjusts"`
}

// Snapshot atomically writes the full state to the snapshot file.
func (s *Store) Snapshot() error {
	s.mu.RLock()
	data := snapshotData{
		Cargos:   cloneCargoMap(s.cargos),
		Slots:    cloneSlotMap(s.slots),
		Plan:     clonePlan(s.plan),
		Alarms:   cloneAlarmMap(s.alarms),
		Sensors:  cloneSensorMap(s.sensors),
		Readings: append([]domain.TemperatureReading(nil), s.readings...),
		Cooling:  cloneCoolingMap(s.cooling),
		Adjusts:  cloneAdjustMap(s.adjusts),
	}
	s.mu.RUnlock()
	if s.snapshot == "" {
		return errors.New("store: snapshot path not set")
	}
	if err := os.MkdirAll(filepath.Dir(s.snapshot), 0o755); err != nil && !os.IsExist(err) {
		return fmt.Errorf("store: mkdir: %w", err)
	}
	buf, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("store: marshal: %w", err)
	}
	tmp := s.snapshot + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o644); err != nil {
		return fmt.Errorf("store: write tmp: %w", err)
	}
	if err := os.Rename(tmp, s.snapshot); err != nil {
		return fmt.Errorf("store: rename: %w", err)
	}
	return nil
}

// Load restores state from the snapshot file. A missing file is not an error.
func (s *Store) Load() error {
	if s.snapshot == "" {
		return errors.New("store: snapshot path not set")
	}
	buf, err := os.ReadFile(s.snapshot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("store: read snapshot: %w", err)
	}
	var data snapshotData
	if err := json.Unmarshal(buf, &data); err != nil {
		return fmt.Errorf("store: unmarshal: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if data.Cargos != nil {
		s.cargos = data.Cargos
	}
	if data.Slots != nil {
		s.slots = data.Slots
	}
	if data.Alarms != nil {
		s.alarms = data.Alarms
	}
	if data.Sensors != nil {
		s.sensors = data.Sensors
	}
	if data.Readings != nil {
		s.readings = data.Readings
	}
	if data.Cooling != nil {
		s.cooling = data.Cooling
	}
	if data.Adjusts != nil {
		s.adjusts = data.Adjusts
	}
	if data.Plan.Assignments != nil {
		s.plan = data.Plan
	} else {
		s.plan = domain.NewPlan(time.Now())
	}
	return nil
}

// --- helpers ---

func clonePlan(p domain.LoadingPlan) domain.LoadingPlan {
	return domain.LoadingPlan{
		Version:     p.Version,
		Assignments: cloneAssignments(p.Assignments),
		ModifiedBy:  p.ModifiedBy,
		ModifiedAt:  p.ModifiedAt,
	}
}

func cloneAssignments(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneCargoMap(m map[string]domain.CargoDeclaration) map[string]domain.CargoDeclaration {
	out := make(map[string]domain.CargoDeclaration, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneSlotMap(m map[string]domain.Slot) map[string]domain.Slot {
	out := make(map[string]domain.Slot, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneAlarmMap(m map[string]domain.Alarm) map[string]domain.Alarm {
	out := make(map[string]domain.Alarm, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneSensorMap(m map[string]domain.Sensor) map[string]domain.Sensor {
	out := make(map[string]domain.Sensor, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneCoolingMap(m map[string]domain.CoolingMachineStatus) map[string]domain.CoolingMachineStatus {
	out := make(map[string]domain.CoolingMachineStatus, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneAdjustMap(m map[string]domain.SlotAdjustment) map[string]domain.SlotAdjustment {
	out := make(map[string]domain.SlotAdjustment, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// SnapshotPath returns the configured snapshot file path.
func (s *Store) SnapshotPath() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshot
}
