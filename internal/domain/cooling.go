package domain

import (
	"fmt"
	"time"
)

// CoolingCheckInterval is the chief officer's 6-hourly confirmation cadence.
const CoolingCheckInterval = 6 * time.Hour

// CoolingMachineStatus records a chief officer's periodic confirmation of a hold section.
type CoolingMachineStatus struct {
	ID           string    `json:"id"`
	Section      string    `json:"section"`
	Operational  bool      `json:"operational"`
	ConfirmedBy  string    `json:"confirmed_by"` // ship's chief officer (大副)
	ConfirmedAt  time.Time `json:"confirmed_at"`
	NextCheckDue time.Time `json:"next_check_due"`
}

// ConfirmCooling records a 6-hourly confirmation and schedules the next check.
func ConfirmCooling(id, section, by string, operational bool, now time.Time) CoolingMachineStatus {
	return CoolingMachineStatus{
		ID:           id,
		Section:      section,
		Operational:  operational,
		ConfirmedBy:  by,
		ConfirmedAt:  now,
		NextCheckDue: now.Add(CoolingCheckInterval),
	}
}

// IsOverdue reports whether the 6-hour confirmation window has elapsed.
func (c CoolingMachineStatus) IsOverdue(now time.Time) bool {
	return !now.Before(c.NextCheckDue)
}

// Validate confirms the chief officer identity is set.
func (c CoolingMachineStatus) Validate() error {
	if c.Section == "" {
		return fmt.Errorf("cooling: section required")
	}
	if c.ConfirmedBy == "" {
		return fmt.Errorf("cooling: chief officer id required")
	}
	return nil
}
