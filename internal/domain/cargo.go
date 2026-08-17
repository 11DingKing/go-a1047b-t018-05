package domain

import (
	"errors"
	"fmt"
	"time"
)

// CargoType identifies a class of heat-sensitive goods carried on the Arctic express.
type CargoType string

const (
	CargoTypeEnergyStorage CargoType = "energy_storage" // 储能柜
	CargoTypePowerBattery  CargoType = "power_battery"  // 动力电池
	CargoTypePhotovoltaic  CargoType = "photovoltaic"   // 光伏组件
)

// IsBattery reports whether the cargo is battery-class: it must be berthed
// adjacent to a cooling machine and isolated by section from photovoltaic cargo.
func (c CargoType) IsBattery() bool {
	return c == CargoTypeEnergyStorage || c == CargoTypePowerBattery
}

// CargoStatus tracks a declaration through the voyage lifecycle.
type CargoStatus string

const (
	CargoStatusDeclared     CargoStatus = "declared"
	CargoStatusSlotAssigned CargoStatus = "slot_assigned"
	CargoStatusConfirmed    CargoStatus = "confirmed"
	CargoStatusLoaded       CargoStatus = "loaded"
	CargoStatusInTransit    CargoStatus = "in_transit"
	CargoStatusDisputed     CargoStatus = "disputed"
	CargoStatusCleared      CargoStatus = "cleared"
)

// TemperatureRange is a closed [Min, Max] interval in degrees Celsius.
type TemperatureRange struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

// Validate checks the interval is well formed.
func (t TemperatureRange) Validate() error {
	if t.Min > t.Max {
		return fmt.Errorf("temperature range: min %.2f exceeds max %.2f", t.Min, t.Max)
	}
	return nil
}

// Contains reports whether a reading falls within the range (inclusive).
func (t TemperatureRange) Contains(v float64) bool {
	return v >= t.Min && v <= t.Max
}

// BatteryRegulatedRange is the statutory envelope for battery-class cargo: 5–15 °C.
var BatteryRegulatedRange = TemperatureRange{Min: 5, Max: 15}

// CargoDeclaration captures a cargo owner's declaration of temperature range and insured value.
type CargoDeclaration struct {
	ID             string           `json:"id"`
	OwnerID        string           `json:"owner_id"`
	Type           CargoType        `json:"type"`
	RequestedRange TemperatureRange `json:"requested_range"`
	InsuranceValue float64          `json:"insurance_value"`
	Status         CargoStatus      `json:"status"`
	DeclaredAt     time.Time        `json:"declared_at"`
}

// Validate checks owner, type, range, insurance, and battery-regulation compliance.
func (c CargoDeclaration) Validate() error {
	if c.ID == "" {
		return errors.New("cargo: id is required")
	}
	if c.OwnerID == "" {
		return errors.New("cargo: owner id is required")
	}
	switch c.Type {
	case CargoTypeEnergyStorage, CargoTypePowerBattery, CargoTypePhotovoltaic:
	default:
		return fmt.Errorf("cargo: unknown type %q", c.Type)
	}
	if err := c.RequestedRange.Validate(); err != nil {
		return fmt.Errorf("cargo: %w", err)
	}
	if c.InsuranceValue < 0 {
		return errors.New("cargo: insurance value must be non-negative")
	}
	if c.Type.IsBattery() &&
		(!BatteryRegulatedRange.Contains(c.RequestedRange.Min) || !BatteryRegulatedRange.Contains(c.RequestedRange.Max)) {
		return fmt.Errorf("cargo: battery requested range %.2f–%.2f °C outside regulated 5–15 °C", c.RequestedRange.Min, c.RequestedRange.Max)
	}
	return nil
}
