package workerhealth

import (
	"errors"
	"slices"
	"sync"
	"time"
)

// Group state and reason codes of contract section 12. A group and its members
// take the overall values of a monitor, and unknown.
const (
	OverallUnknown = "unknown"

	ReasonReplicaUnknown  = "replica_unknown"
	ReasonNoActiveReplica = "no_active_replica"
)

// Member is one replica of a group, by replica and run (WH-GRP-01).
type Member struct {
	Replica, Run string
	State        string // an overall value, or OverallUnknown
}

// GroupAssessment describes a group at one moment. It shares nothing with the
// group.
type GroupAssessment struct {
	Overall string
	Members []Member // ordered by replica name
	Reasons []string // the group's own codes only (WH-GRP-07)
}

// Group puts the snapshots of a worker's replicas together. It is safe to use
// from several goroutines. It cannot notice a replica that never published
// (WH-GRP-08).
type Group struct {
	mu                sync.Mutex
	snapshotMaxAge    time.Duration
	ownerlessDeadline time.Duration
	clock             Clock
	origin            time.Duration
	held              map[string]report
	heardActive       bool
	lastActive        time.Duration // when an active member's snapshot arrived
}

// report is what a group keeps of a snapshot. Instants are on the group's
// monotonic clock, except start.
type report struct {
	run       string
	uptime    time.Duration
	start     time.Time // the recorded start of the run (WH-GRP-04)
	ownership Ownership
	finished  bool // completed or disabled: not a member (WH-GRP-05)
	overall   string
	received  time.Duration
}

// NewGroup makes an empty group. Both durations must be positive.
func NewGroup(snapshotMaxAge, ownerlessDeadline time.Duration, clock Clock) (*Group, error) {
	if snapshotMaxAge <= 0 || ownerlessDeadline <= 0 {
		return nil, errors.New("workerhealth: a group's durations must be positive")
	}
	if clock == nil {
		return nil, errors.New("workerhealth: a clock is required")
	}
	return &Group{
		snapshotMaxAge:    snapshotMaxAge,
		ownerlessDeadline: ownerlessDeadline,
		clock:             clock,
		origin:            clock.Monotonic(),
		held:              map[string]report{},
	}, nil
}

// Publish gives the group a replica's snapshot. One that does not replace the
// snapshot held has no effect, then or later (WH-GRP-04).
func (g *Group) Publish(snapshot Snapshot) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.clock.Monotonic() - g.origin
	next := report{
		run:       snapshot.Identity.Run,
		uptime:    snapshot.Uptime,
		start:     snapshot.CapturedAt.Round(0).Add(-snapshot.Uptime),
		ownership: snapshot.Ownership,
		finished:  snapshot.Progress == ProgressCompleted || snapshot.Progress == ProgressDisabled,
		overall:   snapshot.Overall,
		received:  now,
	}
	if held, ok := g.held[snapshot.Identity.Replica]; ok {
		if held.run == next.run {
			if next.uptime <= held.uptime {
				return
			}
		} else if !held.finished && !next.start.After(held.start) {
			return
		}
	}
	g.held[snapshot.Identity.Replica] = next
	if !next.finished && next.ownership == Active {
		g.heardActive, g.lastActive = true, now
	}
}

// Forget removes a replica that the host says is gone.
func (g *Group) Forget(replica string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.held, replica)
}

// usable reports whether the values a member is judged by are ones this version
// knows. A report that lacks one, or has a newer one, must not read as healthy.
func (r report) usable() bool {
	switch r.overall {
	case OverallHealthy, OverallStarting, OverallDegraded, OverallUnhealthy:
		return r.ownership == Active || r.ownership == Standby
	}
	return false
}

// worse orders the states of WH-GRP-02.
var worse = map[string]int{
	OverallHealthy:   1,
	OverallStarting:  2,
	OverallDegraded:  3,
	OverallUnknown:   4,
	OverallUnhealthy: 5,
}

// Assess answers for the group at one moment.
func (g *Group) Assess() GroupAssessment {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.clock.Monotonic() - g.origin
	a := GroupAssessment{Overall: OverallUnknown, Members: []Member{}, Reasons: []string{}}

	names := make([]string, 0, len(g.held))
	for name, r := range g.held {
		if !r.finished {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return a
	}
	slices.Sort(names)

	a.Overall = OverallHealthy
	unknown, allStandby := false, true
	var earliest time.Duration
	for i, name := range names {
		r := g.held[name]
		state := r.overall
		if now-r.received > g.snapshotMaxAge || !r.usable() {
			state, unknown = OverallUnknown, true
		}
		a.Members = append(a.Members, Member{Replica: name, Run: r.run, State: state})
		if worse[state] > worse[a.Overall] {
			a.Overall = state
		}
		allStandby = allStandby && r.ownership == Standby
		if start := r.received - r.uptime; i == 0 || start < earliest {
			earliest = start
		}
	}
	if unknown {
		a.Reasons = append(a.Reasons, ReasonReplicaUnknown)
	}

	since := earliest
	if g.heardActive {
		since = g.lastActive
	}
	// Compared this way round, a very long uptime cannot overflow.
	if allStandby && since < now-g.ownerlessDeadline {
		a.Overall = OverallUnhealthy
		a.Reasons = append(a.Reasons, ReasonNoActiveReplica)
	}
	return a
}
