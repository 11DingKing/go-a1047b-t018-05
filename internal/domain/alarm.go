package domain

import (
	"fmt"
	"time"
)

// AlarmLevel follows the three-tier escalation scheme.
type AlarmLevel int

const (
	AlarmLevel1 AlarmLevel = 1
	AlarmLevel2 AlarmLevel = 2
	AlarmLevel3 AlarmLevel = 3
)

// AlarmStatus tracks response and escalation.
type AlarmStatus string

const (
	AlarmStatusOpen      AlarmStatus = "open"
	AlarmStatusAcked     AlarmStatus = "acknowledged"
	AlarmStatusResolved  AlarmStatus = "resolved"
	AlarmStatusEscalated AlarmStatus = "escalated"
)

// AlarmAckWindow is the maximum time to acknowledge before auto-escalation.
const AlarmAckWindow = 30 * time.Minute

// Alarm represents a temperature-deviation event on a monitored cargo/slot.
type Alarm struct {
	ID            string      `json:"id"`
	CargoID       string      `json:"cargo_id"`
	SlotID        string      `json:"slot_id"`
	Level         AlarmLevel  `json:"level"`
	Status        AlarmStatus `json:"status"`
	TriggeredAt   time.Time   `json:"triggered_at"`
	Deadline      time.Time   `json:"deadline"`
	AckedBy       string      `json:"acked_by,omitempty"`
	AckedAt       time.Time   `json:"acked_at,omitempty"`
	OwnerNotified bool        `json:"owner_notified"`
}

// NewAlarm creates an open alarm for a deviation. Battery-class deviations are
// level 3 per regulation; other cargo defaults to level 2.
func NewAlarm(id, cargoID, slotID string, cargoType CargoType, triggeredAt time.Time) Alarm {
	level := AlarmLevel2
	if cargoType.IsBattery() {
		level = AlarmLevel3
	}
	return Alarm{
		ID:          id,
		CargoID:     cargoID,
		SlotID:      slotID,
		Level:       level,
		Status:      AlarmStatusOpen,
		TriggeredAt: triggeredAt,
		Deadline:    triggeredAt.Add(AlarmAckWindow),
	}
}

// Acknowledge transitions an open alarm to acknowledged by the responder.
func (a *Alarm) Acknowledge(by string, now time.Time) error {
	if a.Status != AlarmStatusOpen {
		return fmt.Errorf("alarm %s: cannot acknowledge in status %s", a.ID, a.Status)
	}
	if by == "" {
		return fmt.Errorf("alarm %s: acknowledger id required", a.ID)
	}
	a.Status = AlarmStatusAcked
	a.AckedBy = by
	a.AckedAt = now
	return nil
}

// Escalate promotes an un-acknowledged, overdue alarm and notifies the cargo owner.
// Returns true if the alarm was escalated by this call.
func (a *Alarm) Escalate(now time.Time) bool {
	if a.Status != AlarmStatusOpen {
		return false
	}
	if now.Before(a.Deadline) {
		return false
	}
	a.Status = AlarmStatusEscalated
	a.OwnerNotified = true
	return true
}

// Resolve closes an acknowledged alarm once the deviation is corrected.
func (a *Alarm) Resolve(now time.Time) error {
	if a.Status != AlarmStatusAcked {
		return fmt.Errorf("alarm %s: cannot resolve in status %s", a.ID, a.Status)
	}
	a.Status = AlarmStatusResolved
	return nil
}

// IsActive reports whether the alarm represents an excursion that is still live
// and holds the cargo: open (just triggered, awaiting response) or escalated
// (overdue and owner-notified). Acknowledged and resolved alarms no longer hold
// the cargo, so a fresh breach after either must open a new alarm. This is the
// single notion of "unresolved" shared by alarm dedup and customs clearance, so
// the two cannot drift apart.
func (a Alarm) IsActive() bool {
	return a.Status == AlarmStatusOpen || a.Status == AlarmStatusEscalated
}

// IsOverdue reports whether the ack window has elapsed without acknowledgment.
func (a Alarm) IsOverdue(now time.Time) bool {
	return a.Status == AlarmStatusOpen && !now.Before(a.Deadline)
}
