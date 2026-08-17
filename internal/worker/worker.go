// Package worker runs the background tasks that keep voyage state consistent:
// overdue-alarm escalation, sensor offline failover, cooling-check reminders and
// periodic state snapshots for crash recovery.
package worker

import (
	"log"
	"sync"
	"time"

	"arcticcargoserver/internal/clock"
	"arcticcargoserver/internal/service"
)

// Worker periodically advances time-dependent policy and snapshots state.
type Worker struct {
	svc    *service.Service
	clock  clock.Clock
	period time.Duration
	stop   chan struct{}
	done   chan struct{}
	mu     sync.Mutex
	run    bool
}

// New constructs a Worker. period is the tick interval.
func New(svc *service.Service, c clock.Clock, period time.Duration) *Worker {
	return &Worker{svc: svc, clock: c, period: period, stop: make(chan struct{}), done: make(chan struct{})}
}

// Start launches the background loop. It is safe to call once.
func (w *Worker) Start() {
	w.mu.Lock()
	if w.run {
		w.mu.Unlock()
		return
	}
	w.run = true
	w.mu.Unlock()
	go w.loop()
}

// Stop signals the loop to exit and blocks until it has stopped.
func (w *Worker) Stop() {
	w.mu.Lock()
	if !w.run {
		w.mu.Unlock()
		return
	}
	w.run = false
	w.mu.Unlock()
	close(w.stop)
	<-w.done
}

// Tick runs one pass of all background policy without waiting for the timer.
// Tests call Tick to make assertions deterministic.
func (w *Worker) Tick() Report {
	return w.runOnce()
}

// Report summarises a single tick for observability and tests.
type Report struct {
	EscalatedAlarms int   `json:"escalated_alarms"`
	SwitchedSensors int   `json:"switched_sensors"`
	OverdueCooling  int   `json:"overdue_cooling"`
	SnapshotErr     error `json:"snapshot_error,omitempty"`
}

func (w *Worker) loop() {
	defer close(w.done)
	t := time.NewTicker(w.period)
	defer t.Stop()
	for {
		select {
		case <-w.stop:
			// best-effort final snapshot on shutdown for recovery.
			if err := w.svc.Snapshot(); err != nil {
				log.Printf("worker: shutdown snapshot: %v", err)
			}
			return
		case <-t.C:
			w.runOnce()
		}
	}
}

func (w *Worker) runOnce() Report {
	escalated := w.svc.EscalateOverdue()
	switched := w.svc.CheckSensors()
	overdue := w.svc.OverdueCooling()
	for _, c := range overdue {
		log.Printf("worker: cooling check overdue for section %s (confirmed by %s at %s)",
			c.Section, c.ConfirmedBy, c.ConfirmedAt.Format(time.RFC3339))
	}
	snapErr := w.svc.Snapshot()
	if snapErr != nil {
		log.Printf("worker: snapshot: %v", snapErr)
	}
	return Report{
		EscalatedAlarms: len(escalated),
		SwitchedSensors: len(switched),
		OverdueCooling:  len(overdue),
		SnapshotErr:     snapErr,
	}
}
