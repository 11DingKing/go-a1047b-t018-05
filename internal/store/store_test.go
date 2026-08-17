package store

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"arcticcargoserver/internal/domain"
)

func TestStore_PersistAndLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	s1 := New(path)
	c := domain.CargoDeclaration{ID: "c1", OwnerID: "o1", Type: domain.CargoTypeEnergyStorage,
		RequestedRange: domain.TemperatureRange{Min: 6, Max: 14}, Status: domain.CargoStatusDeclared}
	s1.SaveCargo(c)
	s1.SaveSlot(domain.Slot{ID: "s1", Section: "A", NearCooler: true})
	_, err := s1.UpdatePlan(0, func(p domain.LoadingPlan) (domain.LoadingPlan, error) {
		return p.Apply(domain.AssignmentChange{
			SlotID: "s1", CargoID: "c1",
			Cargos: map[string]domain.CargoDeclaration{"c1": c},
			Slots:  map[string]domain.Slot{"s1": {ID: "s1", Section: "A", NearCooler: true}},
		}, time.Now())
	})
	if err != nil {
		t.Fatalf("assign: %v", err)
	}
	s1.SaveAlarm(domain.NewAlarm("a1", "c1", "s1", domain.CargoTypeEnergyStorage, time.Now()))
	s1.AppendReading(domain.TemperatureReading{SensorID: "sn1", SlotID: "s1", CargoID: "c1", Value: 10, At: time.Now()})
	if err := s1.Snapshot(); err != nil {
		t.Fatalf("snapshot: %v", err)
	}

	// load into a fresh store and verify recovery
	s2 := New(path)
	if err := s2.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	got, ok := s2.Cargo("c1")
	if !ok {
		t.Fatal("cargo not recovered")
	}
	if got.OwnerID != "o1" {
		t.Fatalf("recovered cargo owner mismatch: %s", got.OwnerID)
	}
	plan := s2.Plan()
	if plan.Assignments["s1"] != "c1" || plan.Version != 1 {
		t.Fatalf("plan not recovered: %+v", plan)
	}
	if _, ok := s2.Alarm("a1"); !ok {
		t.Fatal("alarm not recovered")
	}
	if len(s2.ReadingsForCargo("c1")) != 1 {
		t.Fatal("reading not recovered")
	}
}

func TestStore_LoadMissingFile(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "absent.json"))
	if err := s.Load(); err != nil {
		t.Fatalf("loading a missing snapshot should be a no-op, got %v", err)
	}
}

func TestStore_UpdatePlan_OptimisticConcurrency(t *testing.T) {
	s := New("")
	// first writer commits at version 0 -> 1
	plan, err := s.UpdatePlan(0, func(p domain.LoadingPlan) (domain.LoadingPlan, error) {
		p.Version = 1
		p.ModifiedBy = "disp1"
		return p, nil
	})
	if err != nil || plan.Version != 1 {
		t.Fatalf("first commit failed: err=%v plan=%+v", err, plan)
	}
	// second writer using stale expected version 0 must get a conflict and the latest plan
	plan2, err := s.UpdatePlan(0, func(p domain.LoadingPlan) (domain.LoadingPlan, error) {
		p.Version = 2
		return p, nil
	})
	if err == nil {
		t.Fatal("expected concurrency conflict")
	}
	if plan2.Version != 1 {
		t.Fatalf("conflict should return latest plan v1, got %d", plan2.Version)
	}
	// committing with the correct expected version succeeds
	plan3, err := s.UpdatePlan(1, func(p domain.LoadingPlan) (domain.LoadingPlan, error) {
		p.Version = 2
		p.ModifiedBy = "disp2"
		return p, nil
	})
	if err != nil || plan3.Version != 2 {
		t.Fatalf("second commit at v1 failed: err=%v plan=%+v", err, plan3)
	}
}

func TestStore_UpdatePlan_RollbackOnError(t *testing.T) {
	s := New("")
	_, err := s.UpdatePlan(0, func(p domain.LoadingPlan) (domain.LoadingPlan, error) {
		return p, errSynthetic
	})
	if err == nil {
		t.Fatal("expected error from apply fn")
	}
	if s.Plan().Version != 0 {
		t.Fatal("plan should not advance when apply returns an error")
	}
}

var errSynthetic = errString("synthetic apply failure")

type errString string

func (e errString) Error() string { return string(e) }

func TestStore_ConcurrentAccess(t *testing.T) {
	s := New("")
	const n = 200
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			s.SaveCargo(domain.CargoDeclaration{ID: "c" + itoa(i), OwnerID: "o", Type: domain.CargoTypePhotovoltaic})
			_ = s.Cargos()
			_ = s.Plan()
		}(i)
	}
	wg.Wait()
	if len(s.Cargos()) != n {
		t.Fatalf("expected %d cargos, got %d", n, len(s.Cargos()))
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
