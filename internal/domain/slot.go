package domain

import (
	"errors"
	"fmt"
	"time"
)

// Slot models a single berthing position in a temperature-controlled hold.
type Slot struct {
	ID         string `json:"id"`
	Section    string `json:"section"`     // hold section; battery and PV must differ by section
	NearCooler bool   `json:"near_cooler"` // adjacent to a cooling machine
}

// LoadingPlan is the dispatcher's allocation map. The Version field drives
// optimistic concurrency: a save whose expected version does not match the
// current version is rejected and the caller must reconfirm against the latest.
type LoadingPlan struct {
	Version     int64             `json:"version"`
	Assignments map[string]string `json:"assignments"` // slotID -> cargoID
	ModifiedBy  string            `json:"modified_by"`
	ModifiedAt  time.Time         `json:"modified_at"`
}

// NewPlan returns an empty plan (version 0).
func NewPlan(now time.Time) LoadingPlan {
	return LoadingPlan{Version: 0, Assignments: map[string]string{}, ModifiedAt: now}
}

// AssignmentChange describes a dispatcher's intended single-slot edit. The
// Cargos and Slots maps are snapshots used for rule validation.
type AssignmentChange struct {
	DispatcherID string
	SlotID       string
	CargoID      string // empty means clear the slot
	Cargos       map[string]CargoDeclaration
	Slots        map[string]Slot
}

// ErrConcurrencyConflict is returned when two dispatchers race on the same plan.
var ErrConcurrencyConflict = errors.New("loading plan: concurrency conflict, reconfirm against latest")

// Apply validates the change and returns a new plan with the assignment applied
// and the version incremented. The optimistic-concurrency version check itself
// is performed atomically by the store's UpdatePlan.
func (p LoadingPlan) Apply(change AssignmentChange, now time.Time) (LoadingPlan, error) {
	next := LoadingPlan{
		Version:     p.Version + 1,
		Assignments: cloneAssignments(p.Assignments),
		ModifiedBy:  change.DispatcherID,
		ModifiedAt:  now,
	}
	slot, slotOK := change.Slots[change.SlotID]
	if !slotOK {
		return p, fmt.Errorf("slot %q not found", change.SlotID)
	}
	if change.CargoID == "" {
		delete(next.Assignments, change.SlotID)
		return next, nil
	}
	cargo, cargoOK := change.Cargos[change.CargoID]
	if !cargoOK {
		return p, fmt.Errorf("cargo %q not found", change.CargoID)
	}
	// Rule: battery-class cargo must be berthed adjacent to a cooling machine.
	if cargo.Type.IsBattery() && !slot.NearCooler {
		return p, fmt.Errorf("slot %q: battery cargo %s must be adjacent to a cooler", change.SlotID, cargo.ID)
	}
	// Rule: battery and photovoltaic cargo must be isolated by section (隔舱).
	if err := ensureSectionIsolation(change.SlotID, slot, cargo, next.Assignments, change.Slots, change.Cargos); err != nil {
		return p, err
	}
	// A slot may hold only one cargo; evicting an existing assignment requires a
	// confirmed slot adjustment rather than a direct overwrite.
	if existing, occupied := next.Assignments[change.SlotID]; occupied && existing != change.CargoID {
		return p, fmt.Errorf("slot %q occupied by cargo %s; use a confirmed adjustment to move", change.SlotID, existing)
	}
	next.Assignments[change.SlotID] = change.CargoID
	return next, nil
}

// ensureSectionIsolation rejects co-locating battery and photovoltaic cargo in the same section.
func ensureSectionIsolation(slotID string, slot Slot, cargo CargoDeclaration, assignments map[string]string, slots map[string]Slot, cargos map[string]CargoDeclaration) error {
	for sID, cID := range assignments {
		if sID == slotID {
			continue
		}
		other, ok := cargos[cID]
		if !ok {
			continue
		}
		otherSlot, ok := slots[sID]
		if !ok {
			continue
		}
		mixed := (cargo.Type.IsBattery() && other.Type == CargoTypePhotovoltaic) ||
			(cargo.Type == CargoTypePhotovoltaic && other.Type.IsBattery())
		if mixed && otherSlot.Section == slot.Section {
			return fmt.Errorf("slot %q: %s cargo %s shares section %q with %s cargo %s",
				slotID, cargo.Type, cargo.ID, slot.Section, other.Type, other.ID)
		}
	}
	return nil
}

func cloneAssignments(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// SlotAdjustmentStatus tracks an owner-confirmed berth change.
type SlotAdjustmentStatus string

const (
	SlotAdjustmentPending   SlotAdjustmentStatus = "pending"
	SlotAdjustmentConfirmed SlotAdjustmentStatus = "confirmed"
	SlotAdjustmentRejected  SlotAdjustmentStatus = "rejected"
)

// SlotAdjustment is a proposed berth change awaiting the cargo owner's written confirmation.
type SlotAdjustment struct {
	ID          string               `json:"id"`
	CargoID     string               `json:"cargo_id"`
	OwnerID     string               `json:"owner_id"`
	FromSlotID  string               `json:"from_slot_id"`
	ToSlotID    string               `json:"to_slot_id"`
	Reason      string               `json:"reason"`
	Status      SlotAdjustmentStatus `json:"status"`
	RequestedBy string               `json:"requested_by"`
	RequestedAt time.Time            `json:"requested_at"`
	ConfirmedAt time.Time            `json:"confirmed_at,omitempty"`
}
