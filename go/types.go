// Package workerhealth observes one replica of a worker and answers whether
// it is live, ready, progressing and recovered. It is written to sections 2 to
// 11 of docs/CONTRACT.md, version 0.2-draft. It never schedules, retries,
// restarts or takes work.
package workerhealth

import "time"

// Clock is the monitor's source of time. Every rule can be tested by
// replacing it (WH-TIME-02).
type Clock interface {
	// Now is the wall time. It is read once, when a run starts.
	Now() time.Time
	// Monotonic is the time since a fixed, arbitrary origin. It never goes
	// back, and a change to the wall clock does not change it.
	Monotonic() time.Duration
}

type systemClock struct{ origin time.Time }

// SystemClock is the clock of the running process.
func SystemClock() Clock { return systemClock{origin: time.Now()} }

func (systemClock) Now() time.Time             { return time.Now() }
func (c systemClock) Monotonic() time.Duration { return time.Since(c.origin) }

// Identity names one process lifetime of one replica.
type Identity struct {
	Worker, Replica, Run string
}

// DemandTracking says whether the host reports how much work is waiting.
type DemandTracking string

const (
	DemandTracked    DemandTracking = "tracked"
	DemandNotTracked DemandTracking = "none"
)

// Options are all required (WH-OPT-01).
type Options struct {
	HeartbeatTimeout       time.Duration
	StartupDeadline        time.Duration
	NextCycleDeadline      time.Duration
	CycleBudget            time.Duration
	MaxCycleBudget         time.Duration
	UsefulProgressDeadline time.Duration
	DemandMaxAge           time.Duration
	DependencyMaxAge       time.Duration
	DemandTracking         DemandTracking
}

// Ownership says whether the replica currently holds the work.
type Ownership string

const (
	Active  Ownership = "active"
	Standby Ownership = "standby"
)

// DependencyState is one observation of a dependency.
type DependencyState string

const (
	DependencyHealthy     DependencyState = "healthy"
	DependencyDegraded    DependencyState = "degraded"
	DependencyUnavailable DependencyState = "unavailable"
	DependencyUnknown     DependencyState = "unknown"
)

// The answers, spelled as the contract spells them.
const (
	Live    = "live"
	NotLive = "not_live"

	Ready    = "ready"
	NotReady = "not_ready"

	ProgressDisabled      = "disabled"
	ProgressCompleted     = "completed"
	ProgressStopping      = "stopping"
	ProgressStartupFailed = "startup_failed"
	ProgressStarting      = "starting"
	ProgressStandby       = "standby"
	ProgressStalled       = "stalled"
	ProgressActive        = "active"
	ProgressIdle          = "idle"
	ProgressWaiting       = "waiting"
	ProgressUnverified    = "unverified"

	OverallUnhealthy = "unhealthy"
	OverallDegraded  = "degraded"
	OverallStarting  = "starting"
	OverallHealthy   = "healthy"

	NotApplicable = "not_applicable"

	DemandEmpty          = "empty"
	DemandPending        = "pending"
	DemandUnknown        = "unknown"
	DemandStateUntracked = "not_tracked"

	HistoryKnown   = "known"
	HistoryUnknown = "unknown"
)

// Reason codes.
const (
	ReasonNotLive               = "not_live"
	ReasonStartupDeadline       = "startup_deadline_exceeded"
	ReasonStartupReported       = "startup_reported_failed"
	ReasonCycleOverrun          = "cycle_overrun"
	ReasonNextCycleOverdue      = "next_cycle_overdue"
	ReasonNoUsefulProgress      = "no_useful_progress"
	ReasonStandbyNotConfirmed   = "standby_not_confirmed"
	ReasonRecoveryUnconfirmed   = "recovery_unconfirmed"
	ReasonLastCycleFailed       = "last_cycle_failed"
	ReasonAdmissionRefused      = "admission_refused"
	ReasonDependencyUnavailable = "dependency_unavailable"
	ReasonDependencyDegraded    = "dependency_degraded"
	ReasonDependencyUnknown     = "dependency_unknown"
	ReasonDemandUnknown         = "demand_unknown"
	ReasonStopping              = "stopping"
)

// RecoverySeed is what the host knows about an earlier run's failure. A zero
// OpenedAt means none is open.
type RecoverySeed struct {
	OpenedAt time.Time
	Cause    string
}

// ClosedRecovery is the last failure that was proven fixed.
type ClosedRecovery struct {
	OpenedAt, ClosedAt time.Time
	Duration           time.Duration
}

// Recovery is the record of WH-REC-07. OpenedAt, Cause and FailedCycles have a
// meaning only while Open.
type Recovery struct {
	History      string
	Open         bool
	OpenedAt     time.Time
	Cause        string
	FailedCycles int
	LastClosed   *ClosedRecovery
}

// Demand is the current reading. Count is set only while it is pending.
type Demand struct {
	State string
	Count int64
}

// Snapshot describes one moment. It shares nothing with the monitor.
type Snapshot struct {
	Identity        Identity
	CapturedAt      time.Time
	Uptime          time.Duration
	Ownership       Ownership
	Liveness        string
	Readiness       string
	NotReadyReasons []string
	Progress        string
	Overall         string
	Reasons         []string
	CauseUnresolved bool
	Demand          Demand
	Dependencies    map[string]DependencyState
	Recovery        Recovery
	RejectedSignals int64
}
