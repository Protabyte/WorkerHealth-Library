package workerhealth

import (
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"
)

// Monitor watches one replica. It is safe to use from several goroutines.
//
// All instants inside it are durations since the run started.
type Monitor struct {
	mu       sync.Mutex
	identity Identity
	o        Options
	clock    Clock
	disabled bool

	startWall time.Time
	startMono time.Duration
	changed   time.Duration // when the last signal was applied
	alive     time.Duration // the last liveness signal

	started        bool // startup has completed
	reported       bool // the host reported that startup failed
	standby        bool
	standbySeen    time.Duration
	activeSince    time.Duration
	refused        bool
	stopping       bool
	completed      bool
	dependencies   map[string]dependency
	recovery       Recovery
	rejected       int64
	lastEnd        time.Duration
	lastEndFailed  bool
	cycle          *cycleState
	cycles         uint64
	everUseful     bool
	lastUseful     time.Duration
	observed       bool
	observedAt     time.Duration // the observation's time, not its receipt
	observedKnown  bool
	observedCount  int64
	presumed       bool // eligible work is presumed to remain
	presumedSince  time.Duration
	extendingCycle uint64 // the one cycle of WH-PRG-04; 0: the next to begin
}

type dependency struct {
	state    DependencyState
	required bool
	at       time.Duration
}

type cycleState struct {
	seq       uint64
	budget    time.Duration // declared and capped; 0: not declared
	from      time.Duration // start of the window of WH-CYC-06
	useful    time.Duration // last useful work in that window, or from
	ownUseful bool          // this cycle itself recorded useful work
}

// Cycle is one pass of the work loop. Signals on a cycle that is no longer
// current are counted and ignored (WH-CYC-02).
type Cycle struct {
	m   *Monitor
	seq uint64
}

var codePattern = regexp.MustCompile(`^[a-z0-9_.]{1,64}$`)

func failureCode(code string) string {
	if codePattern.MatchString(code) {
		return code
	}
	return "unclassified"
}

// Start begins a run. seed may be nil.
func Start(identity Identity, options Options, clock Clock, seed *RecoverySeed) (*Monitor, error) {
	for _, d := range []struct {
		name  string
		value time.Duration
	}{
		{"HeartbeatTimeout", options.HeartbeatTimeout},
		{"StartupDeadline", options.StartupDeadline},
		{"NextCycleDeadline", options.NextCycleDeadline},
		{"CycleBudget", options.CycleBudget},
		{"MaxCycleBudget", options.MaxCycleBudget},
		{"UsefulProgressDeadline", options.UsefulProgressDeadline},
		{"DemandMaxAge", options.DemandMaxAge},
		{"DependencyMaxAge", options.DependencyMaxAge},
	} {
		if d.value <= 0 {
			return nil, fmt.Errorf("workerhealth: %s must be positive", d.name)
		}
	}
	if options.CycleBudget > options.MaxCycleBudget {
		return nil, errors.New("workerhealth: CycleBudget must not exceed MaxCycleBudget")
	}
	if options.DemandTracking != DemandTracked && options.DemandTracking != DemandNotTracked {
		return nil, fmt.Errorf("workerhealth: unknown DemandTracking %q", options.DemandTracking)
	}
	m, err := newMonitor(identity, clock)
	if err != nil {
		return nil, err
	}
	m.o = options
	if seed != nil {
		m.recovery.History = HistoryKnown
		if !seed.OpenedAt.IsZero() {
			m.recovery.Open = true
			m.recovery.OpenedAt = seed.OpenedAt.Round(0).UTC()
			// An open record always holds a cause (WH-REC-07).
			m.recovery.Cause = failureCode(seed.Cause)
		}
	}
	return m, nil
}

// Disabled describes a replica that is not scheduled in this deployment. It
// ignores every signal.
func Disabled(identity Identity, clock Clock) (*Monitor, error) {
	m, err := newMonitor(identity, clock)
	if err != nil {
		return nil, err
	}
	m.disabled = true
	return m, nil
}

func newMonitor(identity Identity, clock Clock) (*Monitor, error) {
	if clock == nil {
		return nil, errors.New("workerhealth: a clock is required")
	}
	return &Monitor{
		identity: identity,
		clock:    clock,
		// Round(0) drops Go's monotonic reading: recorded times are wall
		// times in UTC, and only the clock measures elapsed time.
		startWall:    clock.Now().Round(0).UTC(),
		startMono:    clock.Monotonic(),
		dependencies: map[string]dependency{},
		recovery:     Recovery{History: HistoryUnknown},
	}, nil
}

// signal applies one signal. The clock is read before anything changes, so a
// clock that panics leaves no trace of the signal (WH-SAFE-04).
func (m *Monitor) signal(apply func(now time.Duration)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.disabled {
		return
	}
	now := m.clock.Monotonic() - m.startMono
	m.settle(now) // what began before this signal
	apply(now)
	m.changed = now
	m.settle(now) // what this signal makes hold
}

// Heartbeat says that the loop is running, and nothing more (WH-LIV-03).
func (m *Monitor) Heartbeat() {
	m.signal(func(now time.Duration) { m.alive = now })
}

// BeginCycle starts a pass, abandoning any that is in flight. A budget of zero
// or less declares none.
func (m *Monitor) BeginCycle(budget time.Duration) *Cycle {
	handle := &Cycle{m: m}
	m.signal(func(now time.Duration) {
		m.alive = now
		m.cycles++
		next := &cycleState{seq: m.cycles, from: now, useful: now}
		if m.cycle != nil { // a replaced cycle does not restart the window
			next.from, next.useful = m.cycle.from, m.cycle.useful
		}
		if budget > 0 {
			next.budget = min(budget, m.o.MaxCycleBudget)
		}
		m.cycle = next
		if m.extendingCycle == 0 {
			m.extendingCycle = next.seq
		}
		handle.seq = next.seq
	})
	return handle
}

// Ownership reports whether this replica holds the work.
func (m *Monitor) Ownership(ownership Ownership) error {
	if ownership != Active && ownership != Standby {
		return fmt.Errorf("workerhealth: unknown ownership %q", ownership)
	}
	m.signal(func(now time.Duration) {
		m.alive = now
		if ownership == Standby {
			if !m.standby {
				m.cycle = nil // abandoned, and its window with it
			}
			m.standby, m.standbySeen = true, now
			m.completeStartup()
		} else if m.standby {
			m.standby, m.activeSince = false, now
			m.moveAnchor()
		}
	})
	return nil
}

// Demand reports the eligible work waiting. age is how old the reading already
// is; zero for one just taken. A negative count is a caller error.
func (m *Monitor) Demand(eligible int64, age time.Duration) error {
	if eligible < 0 {
		return errors.New("workerhealth: a demand count must not be negative")
	}
	m.observe(eligible, true, age)
	return nil
}

// DemandNotRead reports that the reading failed or is not known (WH-DEM-02).
func (m *Monitor) DemandNotRead(age time.Duration) { m.observe(0, false, age) }

func (m *Monitor) observe(count int64, known bool, age time.Duration) {
	m.signal(func(now time.Duration) {
		if age < 0 || (m.observed && now-age < m.observedAt) {
			m.rejected++
			return
		}
		m.observed, m.observedAt = true, now-age
		m.observedKnown, m.observedCount = known, count
		switch {
		case !known: // the presumption stands (WH-DEM-03)
		case count == 0:
			m.presumed = false
		case !m.presumed:
			m.presumed, m.presumedSince = true, now
			m.moveAnchor()
		}
	})
}

// Dependency reports one observation. The name follows the failure code
// pattern (WH-SAFE-01); any other is a caller error.
func (m *Monitor) Dependency(name string, state DependencyState, required bool) error {
	if !codePattern.MatchString(name) {
		return errors.New("workerhealth: a dependency name must match [a-z0-9_.]{1,64}")
	}
	switch state {
	case DependencyHealthy, DependencyDegraded, DependencyUnavailable, DependencyUnknown:
	default:
		return fmt.Errorf("workerhealth: unknown dependency state %q", state)
	}
	m.signal(func(now time.Duration) {
		m.dependencies[name] = dependency{state: state, required: required, at: now}
	})
	return nil
}

// Admission says whether the host lets this replica accept work.
func (m *Monitor) Admission(admitted bool) {
	m.signal(func(time.Duration) { m.refused = !admitted })
}

// StartupFailed reports that initialization failed.
func (m *Monitor) StartupFailed(code string) {
	m.signal(func(now time.Duration) {
		m.reported = true
		m.open(now, failureCode(code))
	})
}

// Stopping reports that an orderly shutdown has begun.
func (m *Monitor) Stopping() {
	m.signal(func(time.Duration) { m.stopping = true })
}

// Completed reports that a one-shot worker finished.
func (m *Monitor) Completed() {
	m.signal(func(time.Duration) { m.completed = true })
}

// UsefulWork records units of work that were committed.
func (c *Cycle) UsefulWork(units int64) error {
	if units < 0 {
		return errors.New("workerhealth: units must not be negative")
	}
	c.current(func(now time.Duration) {
		if units == 0 {
			return
		}
		c.m.cycle.useful, c.m.cycle.ownUseful = now, true
		c.m.everUseful, c.m.lastUseful = true, now
		c.m.moveAnchor()
	})
	return nil
}

// Complete ends the pass successfully.
func (c *Cycle) Complete() { c.end(endCompleted, "") }

// NoWorkClaimed ends a pass that found nothing to take.
func (c *Cycle) NoWorkClaimed() { c.end(endNoWorkClaimed, "") }

// Skip ends a pass that was not run.
func (c *Cycle) Skip() { c.end(endSkipped, "") }

// Fail ends the pass with a failure code. A deadline the host enforces is
// reported here, not as a cancellation.
func (c *Cycle) Fail(code string) { c.end(endFailed, failureCode(code)) }

// Cancel ends a pass that was called off.
func (c *Cycle) Cancel() { c.end(endCancelled, "") }

type cycleResult int

const (
	endCompleted cycleResult = iota
	endNoWorkClaimed
	endSkipped
	endFailed
	endCancelled
)

// current applies a signal of this cycle, or counts it as rejected.
func (c *Cycle) current(apply func(now time.Duration)) {
	c.m.signal(func(now time.Duration) {
		if c.m.cycle == nil || c.m.cycle.seq != c.seq {
			c.m.rejected++
			return
		}
		c.m.alive = now
		apply(now)
	})
}

func (c *Cycle) end(result cycleResult, code string) {
	c.current(func(now time.Duration) {
		m := c.m
		useful := m.cycle.ownUseful
		m.cycle = nil
		m.lastEnd, m.lastEndFailed = now, result == endFailed
		switch result {
		case endFailed:
			m.open(now, code)
			m.recovery.FailedCycles++
		case endCompleted:
			m.completeStartup()
			if useful {
				m.close(now)
			}
		case endNoWorkClaimed:
			m.completeStartup()
		}
	})
}

func (m *Monitor) completeStartup() { m.started, m.reported = true, false }

// moveAnchor is called whenever the anchor of WH-PRG-03 moves.
func (m *Monitor) moveAnchor() {
	m.extendingCycle = 0
	if m.cycle != nil {
		m.extendingCycle = m.cycle.seq
	}
}

func (m *Monitor) recorded(at time.Duration) time.Time { return m.startWall.Add(at) }

// open opens recovery unless it is open: the first time and cause are kept.
func (m *Monitor) open(at time.Duration, cause string) {
	if m.recovery.Open {
		return
	}
	m.recovery.Open = true
	m.recovery.OpenedAt = m.recorded(at)
	m.recovery.Cause = cause
	m.recovery.FailedCycles = 0
}

func (m *Monitor) close(at time.Duration) {
	if !m.recovery.Open {
		return
	}
	closed := m.recorded(at)
	m.recovery.LastClosed = &ClosedRecovery{
		OpenedAt: m.recovery.OpenedAt,
		ClosedAt: closed,
		Duration: max(0, closed.Sub(m.recovery.OpenedAt)),
	}
	m.recovery.Open = false
	m.recovery.OpenedAt, m.recovery.Cause, m.recovery.FailedCycles = time.Time{}, "", 0
}
