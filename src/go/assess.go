package workerhealth

import "time"

// A condition holds now and began at the instant at, unless a later signal is
// what made it hold.
type condition struct {
	code string
	at   time.Duration
}

// overdue reports whether more than limit has passed since from, and if so the
// instant the limit ran out (WH-TIME-03). It cannot overflow.
func overdue(now, from, limit time.Duration) (time.Duration, bool) {
	if now-from <= limit {
		return 0, false
	}
	return from + limit, true
}

// startupOverdue applies WH-STA-03 and 04.
func (m *Monitor) startupOverdue(now time.Duration) (time.Duration, bool) {
	if m.started {
		return 0, false
	}
	at, ok := overdue(now, 0, m.o.StartupDeadline)
	if !ok {
		return 0, false
	}
	if c := m.cycle; c != nil && c.seq == 1 && c.budget > 0 {
		end, over := overdue(now, c.useful, c.budget)
		if !over {
			return 0, false
		}
		at = max(at, end)
	}
	return at, true
}

// stalls lists what holds at now, in the order of WH-PRG-01 to 03.
func (m *Monitor) stalls(now time.Duration) []condition {
	if !m.started || m.reported {
		return nil
	}
	var holds []condition
	add := func(code string, at time.Duration) { holds = append(holds, condition{code, at}) }

	if m.standby {
		if at, ok := overdue(now, m.standbySeen, m.o.NextCycleDeadline); ok {
			add(ReasonStandbyNotConfirmed, at)
		}
		return holds
	}
	if c := m.cycle; c != nil {
		budget := c.budget
		if budget == 0 {
			budget = m.o.CycleBudget
		}
		if at, ok := overdue(now, c.useful, budget); ok {
			add(ReasonCycleOverrun, at)
		}
	} else if at, ok := overdue(now, max(m.lastEnd, m.activeSince), m.o.NextCycleDeadline); ok {
		add(ReasonNextCycleOverdue, at)
	}
	if m.o.DemandTracking != DemandTracked || !m.presumed {
		return holds
	}
	anchor := max(m.presumedSince, m.activeSince)
	if m.everUseful {
		anchor = max(anchor, m.lastUseful)
	}
	at, ok := overdue(now, anchor, m.o.UsefulProgressDeadline)
	if c := m.cycle; ok && c != nil && c.seq == m.extendingCycle && c.budget > 0 {
		var end time.Duration
		end, ok = overdue(now, c.from, c.budget)
		at = max(at, end)
	}
	if ok {
		add(ReasonNoUsefulProgress, at)
	}
	return holds
}

// settle opens recovery for a startup failure or a stall that holds at now.
// The time it records does not depend on when this runs (WH-TIME-04).
func (m *Monitor) settle(now time.Duration) {
	if m.recovery.Open || m.completed || m.stopping {
		return
	}
	var holds []condition
	if at, ok := m.startupOverdue(now); ok {
		holds = []condition{{ReasonStartupDeadline, at}}
	} else {
		holds = m.stalls(now)
	}
	if len(holds) == 0 {
		return
	}
	var first condition
	for i, c := range holds {
		c.at = max(c.at, m.changed)
		if i == 0 || c.at < first.at { // a tie keeps the earlier in order
			first = c
		}
	}
	m.open(first.at, first.code)
}

func (m *Monitor) demand(now time.Duration) Demand {
	switch {
	case m.disabled:
		return Demand{State: DemandUnknown}
	case m.o.DemandTracking == DemandNotTracked:
		return Demand{State: DemandStateUntracked}
	// Compared this way round, a very old reading's age cannot overflow.
	case !m.observed || !m.observedKnown || m.observedAt < now-m.o.DemandMaxAge:
		return Demand{State: DemandUnknown}
	case m.observedCount == 0:
		return Demand{State: DemandEmpty}
	default:
		return Demand{State: DemandPending, Count: m.observedCount}
	}
}

// Capture answers every question at one moment.
func (m *Monitor) Capture() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.clock.Monotonic() - m.startMono
	if !m.disabled {
		m.settle(now)
	}
	s := Snapshot{
		Identity:        m.identity,
		CapturedAt:      m.recorded(now),
		Uptime:          now,
		Ownership:       Active,
		Liveness:        NotApplicable,
		Readiness:       NotReady,
		NotReadyReasons: []string{},
		Overall:         NotApplicable,
		Reasons:         []string{},
		Demand:          m.demand(now),
		Dependencies:    map[string]DependencyState{},
		Recovery:        m.recovery,
		RejectedSignals: m.rejected,
	}
	if m.standby {
		s.Ownership = Standby
	}
	if m.recovery.LastClosed != nil {
		closed := *m.recovery.LastClosed
		s.Recovery.LastClosed = &closed
	}

	// A dependency's health, and whether any required one is in a state.
	found, required := map[DependencyState]bool{}, map[DependencyState]bool{}
	for name, d := range m.dependencies {
		state := d.state
		if now-d.at > m.o.DependencyMaxAge {
			state = DependencyUnknown
		}
		s.Dependencies[name] = state
		found[state] = true
		if d.required {
			required[state] = true
		}
	}

	switch {
	case m.disabled:
		s.Progress, s.NotReadyReasons = ProgressDisabled, []string{ProgressDisabled}
		return s
	case m.completed:
		s.Progress, s.NotReadyReasons = ProgressCompleted, []string{ProgressCompleted}
		return s
	}

	notLive := now-m.alive > m.o.HeartbeatTimeout
	s.Liveness = Live
	if notLive {
		s.Liveness = NotLive
	}

	_, late := m.startupOverdue(now)
	var stalls []condition
	switch {
	case m.stopping:
		s.Progress = ProgressStopping
	case m.reported || late:
		s.Progress = ProgressStartupFailed
	case !m.started:
		s.Progress = ProgressStarting
	default:
		stalls = m.stalls(now)
		switch {
		case len(stalls) > 0:
			s.Progress = ProgressStalled
		case m.standby:
			s.Progress = ProgressStandby
		case m.cycle != nil:
			s.Progress = ProgressActive
		case s.Demand.State == DemandEmpty:
			s.Progress = ProgressIdle
		case m.everUseful && now-m.lastUseful <= m.o.UsefulProgressDeadline:
			s.Progress = ProgressActive
		case s.Demand.State == DemandPending:
			s.Progress = ProgressWaiting
		default:
			s.Progress = ProgressUnverified
		}
	}

	notReady := func(applies bool, code string) {
		if applies {
			s.NotReadyReasons = append(s.NotReadyReasons, code)
		}
	}
	notReady(s.Progress == ProgressStopping, ProgressStopping)
	notReady(notLive, NotLive)
	notReady(s.Progress == ProgressStartupFailed, ProgressStartupFailed)
	notReady(s.Progress == ProgressStarting, ProgressStarting)
	notReady(m.refused, ReasonAdmissionRefused)
	notReady(required[DependencyUnavailable], ReasonDependencyUnavailable)
	notReady(required[DependencyUnknown], ReasonDependencyUnknown)
	if len(s.NotReadyReasons) == 0 {
		s.Readiness = Ready
	}

	unproven := s.Demand.State == DemandUnknown && s.Progress == ProgressUnverified
	reason := func(applies bool, code string) {
		if applies {
			s.Reasons = append(s.Reasons, code)
		}
	}
	reason(notLive, ReasonNotLive)
	if s.Progress == ProgressStartupFailed {
		reason(late, ReasonStartupDeadline)
		reason(m.reported, ReasonStartupReported)
	}
	for _, c := range stalls {
		reason(true, c.code)
		s.CauseUnresolved = s.CauseUnresolved || c.code == ReasonCycleOverrun
	}
	reason(m.recovery.Open, ReasonRecoveryUnconfirmed)
	reason(m.lastEndFailed, ReasonLastCycleFailed)
	reason(m.refused, ReasonAdmissionRefused)
	reason(found[DependencyUnavailable], ReasonDependencyUnavailable)
	reason(found[DependencyDegraded], ReasonDependencyDegraded)
	reason(found[DependencyUnknown], ReasonDependencyUnknown)
	reason(unproven, ReasonDemandUnknown)
	reason(s.Progress == ProgressStopping, ReasonStopping)

	switch {
	case notLive || s.Progress == ProgressStartupFailed || s.Progress == ProgressStalled:
		s.Overall = OverallUnhealthy
	case m.recovery.Open || m.lastEndFailed || m.refused || unproven || s.Progress == ProgressStopping ||
		found[DependencyDegraded] || found[DependencyUnavailable] || found[DependencyUnknown]:
		s.Overall = OverallDegraded
	case s.Progress == ProgressStarting:
		s.Overall = OverallStarting
	default:
		s.Overall = OverallHealthy
	}
	return s
}
