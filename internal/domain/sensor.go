package domain

import (
	"errors"
	"fmt"
	"time"
)

// SensorStatus tracks a sensor's recording path.
type SensorStatus string

const (
	SensorStatusOnline  SensorStatus = "online"
	SensorStatusOffline SensorStatus = "offline"
	SensorStatusBackup  SensorStatus = "backup" // recording via backup recorder
)

const (
	// OfflineBackupWindow: beyond this continuous offline duration, switch to the
	// backup recorder and freeze acceptance for the affected period.
	OfflineBackupWindow = 2 * time.Hour
	// ContinuityDisputeWindow: a gap larger than this transfers the cargo section
	// to offline appraisal as disputed goods.
	ContinuityDisputeWindow = 4 * time.Hour
)

// ReadingSource identifies which device produced a sample.
type ReadingSource string

const (
	ReadingSourcePrimary ReadingSource = "primary"
	ReadingSourceBackup  ReadingSource = "backup"
)

// TemperatureReading is a single sample at a point in time.
type TemperatureReading struct {
	SensorID string        `json:"sensor_id"`
	SlotID   string        `json:"slot_id"`
	CargoID  string        `json:"cargo_id"`
	Value    float64       `json:"value"`
	At       time.Time     `json:"at"`
	Source   ReadingSource `json:"source"`
}

// AlarmDescriptor is the signal produced when a reading breaches the threshold.
type AlarmDescriptor struct {
	SensorID string
	SlotID   string
	CargoID  string
	Value    float64
	At       time.Time
}

// Sensor monitors a slot's temperature with an independently configured threshold
// (per energy-storage cabinet) plus continuity and failover state.
type Sensor struct {
	ID               string           `json:"id"`
	SlotID           string           `json:"slot_id"`
	CargoID          string           `json:"cargo_id"`
	Status           SensorStatus     `json:"status"`
	Threshold        TemperatureRange `json:"threshold"`
	LastOnlineAt     time.Time        `json:"last_online_at"`
	OfflineSince     time.Time        `json:"offline_since,omitempty"`
	FrozenAcceptance bool             `json:"frozen_acceptance"`
}

// NewSensor constructs an online sensor with the given per-cabinet threshold.
func NewSensor(id, slotID, cargoID string, threshold TemperatureRange, now time.Time) Sensor {
	return Sensor{
		ID:           id,
		SlotID:       slotID,
		CargoID:      cargoID,
		Status:       SensorStatusOnline,
		Threshold:    threshold,
		LastOnlineAt: now,
	}
}

// RecordReading applies a primary reading while online and returns an alarm
// descriptor when the value breaches the per-cabinet threshold.
func (s *Sensor) RecordReading(reading TemperatureReading, now time.Time) (AlarmDescriptor, bool, error) {
	if s.Status != SensorStatusOnline {
		return AlarmDescriptor{}, false, fmt.Errorf("sensor %s: not online (status %s); recover from backup first", s.ID, s.Status)
	}
	if reading.SensorID != s.ID {
		return AlarmDescriptor{}, false, fmt.Errorf("sensor %s: reading belongs to %s", s.ID, reading.SensorID)
	}
	s.LastOnlineAt = now
	if s.Threshold.Contains(reading.Value) {
		return AlarmDescriptor{}, false, nil
	}
	return AlarmDescriptor{
		SensorID: s.ID,
		SlotID:   s.SlotID,
		CargoID:  s.CargoID,
		Value:    reading.Value,
		At:       reading.At,
	}, true, nil
}

// MarkOffline transitions a sensor to offline, recording when continuity broke.
func (s *Sensor) MarkOffline(now time.Time) error {
	if s.Status != SensorStatusOnline {
		return fmt.Errorf("sensor %s: cannot mark offline from status %s", s.ID, s.Status)
	}
	s.Status = SensorStatusOffline
	s.OfflineSince = now
	return nil
}

// CheckOffline evaluates the failover policy. If the sensor has been continuously
// offline beyond OfflineBackupWindow it switches to the backup recorder and
// freezes acceptance for the affected period. Returns true if it just switched.
func (s *Sensor) CheckOffline(now time.Time) bool {
	if s.Status != SensorStatusOffline {
		return false
	}
	if s.OfflineSince.IsZero() {
		return false
	}
	if now.Sub(s.OfflineSince) < OfflineBackupWindow {
		return false
	}
	s.Status = SensorStatusBackup
	s.FrozenAcceptance = true
	return true
}

// BackfillResult summarizes recovery from a backup recorder.
type BackfillResult struct {
	GapStart     time.Time
	GapEnd       time.Time
	Duration     time.Duration
	Disputed     bool // gap exceeds ContinuityDisputeWindow
	FrozenLifted bool
	Readings     []TemperatureReading
}

// RecoverFromBackup fills the offline gap from backup-recorder readings, verifies
// continuity, and lifts the acceptance freeze when the gap is within tolerance.
// A gap exceeding ContinuityDisputeWindow leaves the section disputed; the caller
// transfers the cargo to offline appraisal.
func (s *Sensor) RecoverFromBackup(readings []TemperatureReading, now time.Time) (BackfillResult, error) {
	if s.Status != SensorStatusOffline && s.Status != SensorStatusBackup {
		return BackfillResult{}, fmt.Errorf("sensor %s: not in a recoverable state (status %s)", s.ID, s.Status)
	}
	if s.OfflineSince.IsZero() {
		return BackfillResult{}, errors.New("sensor: no recorded offline start")
	}
	if len(readings) == 0 {
		return BackfillResult{}, errors.New("sensor: no backup readings to backfill")
	}
	gapStart := s.OfflineSince
	gapEnd := now
	for i, r := range readings {
		if r.SensorID != s.ID {
			return BackfillResult{}, fmt.Errorf("sensor: backup reading %d belongs to %s", i, r.SensorID)
		}
		if r.At.Before(gapStart) {
			return BackfillResult{}, fmt.Errorf("sensor: backup reading %d precedes gap start", i)
		}
		if r.At.After(gapEnd) {
			return BackfillResult{}, fmt.Errorf("sensor: backup reading %d after recovery time", i)
		}
		if i > 0 && r.At.Before(readings[i-1].At) {
			return BackfillResult{}, errors.New("sensor: backup readings not ascending")
		}
	}
	res := BackfillResult{
		GapStart: gapStart,
		GapEnd:   gapEnd,
		Duration: gapEnd.Sub(gapStart),
		Readings: append([]TemperatureReading(nil), readings...),
	}
	res.Disputed = res.Duration > ContinuityDisputeWindow
	if !res.Disputed {
		s.Status = SensorStatusOnline
		s.OfflineSince = time.Time{}
		s.FrozenAcceptance = false
		s.LastOnlineAt = gapEnd
		res.FrozenLifted = true
	}
	return res, nil
}
