package workerhealth

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

// Rules the public cases do not pin down. Expected answers are taken from
// docs/CONTRACT.md.

const s = time.Second

// started is a run whose startup is complete at time zero.
func started(t *testing.T, clock *testClock) *Monitor {
	t.Helper()
	m := start(t, clock)
	m.BeginCycle(0).NoWorkClaimed()
	return m
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func expect(t *testing.T, m *Monitor, progress string, reasons ...string) Snapshot {
	t.Helper()
	got := m.Capture()
	slices.Sort(got.Reasons)
	slices.Sort(reasons)
	if got.Progress != progress || !slices.Equal(got.Reasons, reasons) {
		t.Errorf("at %v: %s %v, want %s %v", got.Uptime, got.Progress, got.Reasons, progress, reasons)
	}
	return got
}

func TestUsefulWorkRestartsTheProgressLimit(t *testing.T) { // WH-PRG-03
	clock := &testClock{}
	m := start(t, clock)
	must(t, m.Demand(5, 0))
	first := m.BeginCycle(0)
	clock.set(50*s, false)
	must(t, first.UsefulWork(1))
	first.Complete()
	m.BeginCycle(10 * time.Minute) // a later pass, which cannot extend the limit
	clock.set(100*s, false)
	m.Heartbeat()
	expect(t, m, ProgressActive)
	clock.set(110*s, false) // exactly at the limit (WH-TIME-03)
	expect(t, m, ProgressActive)
	clock.set(111*s, false)
	got := expect(t, m, ProgressStalled, ReasonNoUsefulProgress, ReasonRecoveryUnconfirmed)
	if want := epoch.Add(110 * s); !got.Recovery.OpenedAt.Equal(want) {
		t.Errorf("recovery opened at %v, want %v", got.Recovery.OpenedAt, want)
	}
}

func TestBecomingActiveMovesTheAnchor(t *testing.T) { // WH-PRG-04
	clock := &testClock{}
	m := started(t, clock)
	must(t, m.Demand(5, 0))
	m.BeginCycle(0) // the pass that could extend the first anchor
	clock.set(1*s, false)
	must(t, m.Ownership(Standby))
	clock.set(2*s, false)
	must(t, m.Ownership(Active)) // a new anchor
	clock.set(3*s, false)
	m.BeginCycle(10 * time.Minute) // the first begun after it
	clock.set(100*s, false)
	m.Heartbeat()
	expect(t, m, ProgressActive)
}

func TestSnapshotFactsAndRecordedTimes(t *testing.T) { // WH-TIME-01, WH-SAFE-01
	clock := &testClock{}
	m := start(t, clock)
	clock.set(10*s, false)
	clock.jump = time.Hour
	got := m.Capture()
	if !got.CapturedAt.Equal(epoch.Add(10*s)) || got.CapturedAt.Location() != time.UTC {
		t.Errorf("captured at %v", got.CapturedAt)
	}
	if got.Uptime != 10*s || got.Ownership != Active || got.Identity != (Identity{"w", "r", "1"}) {
		t.Errorf("uptime %v, ownership %s, identity %+v", got.Uptime, got.Ownership, got.Identity)
	}
	must(t, m.Ownership(Standby))
	if got := m.Capture().Ownership; got != Standby {
		t.Errorf("ownership %s", got)
	}
}

func TestBudgetAtTheMaximumIsAllowed(t *testing.T) { // WH-OPT-01
	o := valid()
	o.CycleBudget = o.MaxCycleBudget
	if _, err := Start(Identity{}, o, &testClock{}, nil); err != nil {
		t.Error(err)
	}
}

func TestSeeds(t *testing.T) { // WH-REC-05, WH-REC-07, WH-SAFE-01
	opened := epoch.Add(-time.Hour).In(time.FixedZone("test", 3600))
	record := func(seed *RecoverySeed) Recovery {
		m, err := Start(Identity{}, valid(), &testClock{}, seed)
		must(t, err)
		return m.Capture().Recovery
	}
	if r := record(nil); r.History != HistoryUnknown || r.Open {
		t.Errorf("no seed: %+v", r)
	}
	if r := record(&RecoverySeed{}); r.History != HistoryKnown || r.Open {
		t.Errorf("none open: %+v", r)
	}
	for cause, want := range map[string]string{
		"": "unclassified", "Customer 7": "unclassified", "cycle_overrun": "cycle_overrun",
	} {
		r := record(&RecoverySeed{OpenedAt: opened, Cause: cause})
		if !r.Open || r.Cause != want || !r.OpenedAt.Equal(opened) || r.OpenedAt.Location() != time.UTC {
			t.Errorf("cause %q: %+v", cause, r)
		}
	}
}

func TestSignsOfLife(t *testing.T) { // WH-LIV-01, section 2
	signals := []struct {
		name string
		live bool
		send func(*Monitor, *Cycle)
	}{
		{"nothing", false, func(*Monitor, *Cycle) {}},
		{"heartbeat", true, func(m *Monitor, _ *Cycle) { m.Heartbeat() }},
		{"begin", true, func(m *Monitor, _ *Cycle) { m.BeginCycle(0) }},
		{"useful work", true, func(_ *Monitor, c *Cycle) { must(t, c.UsefulWork(1)) }},
		{"no units", true, func(_ *Monitor, c *Cycle) { must(t, c.UsefulWork(0)) }},
		{"end", true, func(_ *Monitor, c *Cycle) { c.Skip() }},
		{"ownership", true, func(m *Monitor, _ *Cycle) { must(t, m.Ownership(Active)) }},
		{"demand", false, func(m *Monitor, _ *Cycle) { must(t, m.Demand(1, 0)) }},
		{"dependency", false, func(m *Monitor, _ *Cycle) { must(t, m.Dependency("db", DependencyHealthy, true)) }},
		{"admission", false, func(m *Monitor, _ *Cycle) { m.Admission(true) }},
	}
	for _, signal := range signals {
		clock := &testClock{}
		m := start(t, clock)
		c := m.BeginCycle(0)
		clock.set(50*s, false)
		signal.send(m, c)
		clock.set(100*s, false)
		if got := m.Capture().Liveness == Live; got != signal.live {
			t.Errorf("%s: live %v", signal.name, got)
		}
	}
}

func TestSignalsAfterStoppingAndCompletedApply(t *testing.T) { // WH-TIME-05, WH-DEM-01
	for name, end := range map[string]func(*Monitor){"stopping": (*Monitor).Stopping, "completed": (*Monitor).Completed} {
		m := started(t, &testClock{})
		end(m)
		must(t, m.Demand(3, 0))
		must(t, m.Dependency("db", DependencyDegraded, true))
		m.BeginCycle(0).Fail("x")
		got := m.Capture()
		if got.Demand != (Demand{DemandPending, 3}) || got.Dependencies["db"] != DependencyDegraded ||
			!got.Recovery.Open || got.Recovery.Cause != "x" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestNoStallWhileStoppingOrCompleted(t *testing.T) { // section 8
	for name, end := range map[string]func(*Monitor){"stopping": (*Monitor).Stopping, "completed": (*Monitor).Completed} {
		clock := &testClock{}
		m := started(t, clock)
		end(m)
		clock.set(61*s, false) // past the next cycle deadline
		if got := m.Capture(); got.Recovery.Open {
			t.Errorf("%s: %+v", name, got.Recovery)
		}
	}
}

// No declared budget is not a budget of zero, even at the moment a pass begins.
func TestPassWithoutBudgetDoesNotHoldOffStartup(t *testing.T) { // WH-STA-04
	clock := &testClock{}
	m := start(t, clock)
	clock.set(100*s, false)
	m.BeginCycle(0)
	expect(t, m, ProgressStartupFailed, ReasonStartupDeadline, ReasonRecoveryUnconfirmed)
}

func TestPassWithoutBudgetDoesNotExtendTheLimit(t *testing.T) { // WH-PRG-04
	clock := &testClock{}
	m := started(t, clock)
	must(t, m.Demand(5, 0))
	clock.set(100*s, false)
	m.BeginCycle(0)
	expect(t, m, ProgressStalled, ReasonNoUsefulProgress, ReasonRecoveryUnconfirmed)
}

// The clock is read while the monitor is locked, so that signals take effect
// in the order of their times (WH-SAFE-03, WH-TIME-05).
func TestClockIsReadUnderTheLock(t *testing.T) {
	clock := &testClock{}
	m := start(t, clock)
	reads := 0
	clock.onRead = func() {
		reads++
		if m.mu.TryLock() {
			m.mu.Unlock()
			t.Error("the clock was read without the lock")
		}
	}
	c := m.BeginCycle(0)
	for _, signal := range everySignal(t) {
		signal(m, c)
	}
	m.Capture()
	if want := len(everySignal(t)) + 2; reads != want {
		t.Errorf("%d reads, want %d", reads, want)
	}
}

func everySignal(t *testing.T) map[string]func(*Monitor, *Cycle) {
	return map[string]func(*Monitor, *Cycle){
		"heartbeat":       func(m *Monitor, _ *Cycle) { m.Heartbeat() },
		"begin":           func(m *Monitor, _ *Cycle) { m.BeginCycle(0) },
		"ownership":       func(m *Monitor, _ *Cycle) { must(t, m.Ownership(Standby)) },
		"demand":          func(m *Monitor, _ *Cycle) { must(t, m.Demand(0, 0)) },
		"demand not read": func(m *Monitor, _ *Cycle) { m.DemandNotRead(0) },
		"dependency":      func(m *Monitor, _ *Cycle) { must(t, m.Dependency("db", DependencyUnavailable, true)) },
		"admission":       func(m *Monitor, _ *Cycle) { m.Admission(false) },
		"startup failed":  func(m *Monitor, _ *Cycle) { m.StartupFailed("x") },
		"stopping":        func(m *Monitor, _ *Cycle) { m.Stopping() },
		"completed":       func(m *Monitor, _ *Cycle) { m.Completed() },
		"useful work":     func(_ *Monitor, c *Cycle) { must(t, c.UsefulWork(1)) },
		"complete":        func(_ *Monitor, c *Cycle) { c.Complete() },
		"no work":         func(_ *Monitor, c *Cycle) { c.NoWorkClaimed() },
		"skip":            func(_ *Monitor, c *Cycle) { c.Skip() },
		"fail":            func(_ *Monitor, c *Cycle) { c.Fail("x") },
		"cancel":          func(_ *Monitor, c *Cycle) { c.Cancel() },
	}
}

// A clock that panics reaches the caller, leaves the monitor usable and leaves
// no trace of the signal (WH-SAFE-04).
func TestClockPanic(t *testing.T) {
	signals := everySignal(t)
	signals["capture"] = func(m *Monitor, _ *Cycle) { m.Capture() }
	for name, signal := range signals {
		build := func() (*testClock, *Monitor, *Cycle) {
			clock := &testClock{}
			m := started(t, clock)
			must(t, m.Demand(5, 0))
			return clock, m, m.BeginCycle(0)
		}
		clock, m, c := build()
		twinClock, twin, _ := build()
		clock.set(10*s, true)
		func() {
			defer func() {
				if got := recover(); got != "clock failed" {
					t.Errorf("%s: recovered %v", name, got)
				}
			}()
			signal(m, c)
		}()
		if !m.mu.TryLock() {
			t.Fatalf("%s: the monitor was left locked", name)
		}
		m.mu.Unlock()
		for _, at := range []time.Duration{10 * s, 65 * s, 200 * s} {
			clock.set(at, false)
			twinClock.set(at, false)
			if got, want := m.Capture(), twin.Capture(); !reflect.DeepEqual(got, want) {
				t.Errorf("%s at %v: %+v, want %+v", name, at, got, want)
			}
		}
	}
}
