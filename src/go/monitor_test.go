package workerhealth

import (
	"math"
	"slices"
	"sync"
	"testing"
	"time"
)

// Behavior the public cases do not reach. Expected answers are taken from
// docs/CONTRACT.md.

// A clock the test moves. Its wall time is in a zone other than UTC.
type testClock struct {
	mu     sync.Mutex
	at     time.Duration
	jump   time.Duration
	broken bool
	onRead func()
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return epoch.Add(c.jump).In(time.FixedZone("test", 3600))
}

func (c *testClock) Monotonic() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.broken {
		panic("clock failed")
	}
	if c.onRead != nil {
		c.onRead()
	}
	return c.at
}

func (c *testClock) set(at time.Duration, broken bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at, c.broken = at, broken
}

func valid() Options {
	return Options{
		HeartbeatTimeout: time.Minute, StartupDeadline: time.Minute,
		NextCycleDeadline: time.Minute, CycleBudget: time.Minute,
		MaxCycleBudget: time.Hour, UsefulProgressDeadline: time.Minute,
		DemandMaxAge: time.Minute, DependencyMaxAge: time.Minute,
		DemandTracking: DemandTracked,
	}
}

func start(t *testing.T, clock Clock) *Monitor {
	t.Helper()
	m, err := Start(Identity{"w", "r", "1"}, valid(), clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestOptions(t *testing.T) { // WH-OPT-01
	change := map[string]func(*Options){
		"heartbeat": func(o *Options) { o.HeartbeatTimeout = 0 },
		"startup":   func(o *Options) { o.StartupDeadline = -1 },
		"next":      func(o *Options) { o.NextCycleDeadline = 0 },
		"budget":    func(o *Options) { o.CycleBudget = 0 },
		"max":       func(o *Options) { o.MaxCycleBudget = 0 },
		"progress":  func(o *Options) { o.UsefulProgressDeadline = 0 },
		"demand":    func(o *Options) { o.DemandMaxAge = 0 },
		"depend":    func(o *Options) { o.DependencyMaxAge = 0 },
		"over max":  func(o *Options) { o.CycleBudget = 2 * time.Hour },
		"tracking":  func(o *Options) { o.DemandTracking = "" },
	}
	for name, wrong := range change {
		o := valid()
		wrong(&o)
		if _, err := Start(Identity{}, o, &testClock{}, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Start(Identity{}, valid(), nil, nil); err == nil {
		t.Error("no clock: accepted")
	}
}

func TestCallerErrors(t *testing.T) {
	m := start(t, &testClock{})
	c := m.BeginCycle(0)
	for name, err := range map[string]error{
		"units":      c.UsefulWork(-1),
		"count":      m.Demand(-1, 0),
		"ownership":  m.Ownership("other"),
		"state":      m.Dependency("db", "other", true),
		"name":       m.Dependency("Customer 7", DependencyHealthy, true),
		"name, line": m.Dependency("db\n", DependencyHealthy, true),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s := m.Capture()
	if s.RejectedSignals != 0 || len(s.Dependencies) != 0 || s.Demand.State != DemandUnknown {
		t.Errorf("a caller error had an effect: %+v", s)
	}
}

func TestUnsafeCodesAreUnclassified(t *testing.T) { // WH-CYC-05
	for _, code := range []string{"", "a b", "A", "timeout\n", string(make([]byte, 65))} {
		m := start(t, &testClock{})
		m.BeginCycle(0).Fail(code)
		if got := m.Capture().Recovery.Cause; got != "unclassified" {
			t.Errorf("%q: cause %q", code, got)
		}
	}
}

func TestVeryOldDemandIsUnknown(t *testing.T) { // WH-DEM-02
	clock := &testClock{at: 0}
	m := start(t, clock)
	clock.set(time.Second, false)
	if err := m.Demand(0, math.MaxInt64); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Duration{time.Second, time.Hour} {
		clock.set(at, false)
		if got := m.Capture().Demand.State; got != DemandUnknown {
			t.Errorf("at %v: %s", at, got)
		}
	}
}

func TestSnapshotSharesNothing(t *testing.T) { // WH-SAFE-03
	m := start(t, &testClock{})
	if err := m.Dependency("db", DependencyHealthy, true); err != nil {
		t.Fatal(err)
	}
	m.BeginCycle(0).Fail("x")
	c := m.BeginCycle(0)
	if err := c.UsefulWork(1); err != nil {
		t.Fatal(err)
	}
	c.Complete()

	first := m.Capture()
	first.Dependencies["db"] = DependencyUnavailable
	first.Recovery.LastClosed.Duration = time.Hour
	second := m.Capture()
	if second.Dependencies["db"] != DependencyHealthy || second.Recovery.LastClosed.Duration != 0 {
		t.Errorf("the monitor changed: %+v", second)
	}
}

// Run with -race. It cannot prove there is no race.
func TestManyGoroutines(t *testing.T) { // WH-SAFE-03
	m, err := Start(Identity{"w", "r", "1"}, valid(), SystemClock(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for n := range 500 {
				m.Heartbeat()
				c := m.BeginCycle(0)
				_ = c.UsefulWork(1)
				_ = m.Demand(int64(n%2), 0)
				_ = m.Dependency("db", DependencyHealthy, true)
				_ = m.Ownership([]Ownership{Active, Standby}[(i+n)%2])
				m.Admission(n%3 == 0)
				if n%5 == 0 {
					c.Fail("x")
				} else {
					c.Complete()
				}
				s := m.Capture()
				if s.Recovery.Open != slices.Contains(s.Reasons, ReasonRecoveryUnconfirmed) ||
					(s.Readiness == Ready) != (len(s.NotReadyReasons) == 0) {
					t.Errorf("an assessment of two moments: %+v", s)
					return
				}
			}
		})
	}
	wg.Wait()
}
