package workerhealth

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Group rules the public cases do not pin down. Expected answers are taken from
// section 12 of docs/CONTRACT.md.

const (
	maxAge    = 60 * s
	ownerless = 180 * s
)

func newGroup(t *testing.T, clock Clock) *Group {
	t.Helper()
	g, err := NewGroup(maxAge, ownerless, clock)
	must(t, err)
	return g
}

// snap is a healthy active replica whose run started at start and has been up
// for up, on the replica's clock.
func snap(replica, run string, start, up time.Duration) Snapshot {
	return Snapshot{
		Identity: Identity{"w", replica, run}, CapturedAt: epoch.Add(start + up), Uptime: up,
		Ownership: Active, Progress: ProgressActive, Overall: OverallHealthy,
	}
}

func standby(snapshot Snapshot) Snapshot {
	snapshot.Ownership, snapshot.Progress = Standby, ProgressStandby
	return snapshot
}

func finished(snapshot Snapshot, progress string) Snapshot {
	snapshot.Progress, snapshot.Overall = progress, NotApplicable
	return snapshot
}

func shows(t *testing.T, name string, g *Group, overall string, members map[string]string, reasons ...string) {
	t.Helper()
	got := g.Assess()
	have := map[string]string{}
	for _, m := range got.Members {
		have[m.Replica] = m.Run + " " + m.State
	}
	slices.Sort(got.Reasons)
	slices.Sort(reasons)
	if got.Overall != overall || fmt.Sprint(have) != fmt.Sprint(members) || !slices.Equal(got.Reasons, reasons) {
		t.Errorf("%s: %s %v %v, want %s %v %v", name, got.Overall, have, got.Reasons, overall, members, reasons)
	}
}

func TestGroupOptions(t *testing.T) { // WH-OPT-01
	for name, make := range map[string]func() (*Group, error){
		"age":      func() (*Group, error) { return NewGroup(0, s, &testClock{}) },
		"deadline": func() (*Group, error) { return NewGroup(s, 0, &testClock{}) },
		"negative": func() (*Group, error) { return NewGroup(s, -1, &testClock{}) },
		"clock":    func() (*Group, error) { return NewGroup(s, s, nil) },
	} {
		if _, err := make(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestWhichSnapshotReplacesWhich(t *testing.T) { // WH-GRP-04
	held := snap("r1", "a", 100*s, 20*s)
	for _, c := range []struct {
		name     string
		held     Snapshot
		next     Snapshot
		replaces bool
	}{
		{"same run, longer uptime", held, snap("r1", "a", 100*s, 21*s), true},
		{"same run, equal uptime", held, snap("r1", "a", 100*s, 20*s), false},
		{"same run, shorter uptime", held, snap("r1", "a", 100*s, 19*s), false},
		{"later start", held, snap("r1", "b", 101*s, 1*s), true},
		{"equal start", held, snap("r1", "b", 100*s, 90*s), false},
		{"earlier start, captured later", held, snap("r1", "b", 99*s, 500*s), false},
		{"completed gives way to an earlier start", finished(held, ProgressCompleted), snap("r1", "b", 5*s, 1*s), true},
		{"disabled gives way to an equal start", finished(held, ProgressDisabled), snap("r1", "b", 100*s, 1*s), true},
		{"completed, same run, shorter uptime", finished(held, ProgressCompleted), snap("r1", "a", 100*s, 1*s), false},
	} {
		g := newGroup(t, &testClock{})
		g.Publish(c.held)
		c.next.Overall = OverallDegraded
		g.Publish(c.next)
		got := g.Assess().Members
		if replaced := len(got) == 1 && got[0].State == OverallDegraded; replaced != c.replaces {
			t.Errorf("%s: members %v", c.name, got)
		}
	}
}

func TestIgnoredSnapshotHasNoEffect(t *testing.T) { // WH-GRP-04
	clock := &testClock{}
	g := newGroup(t, clock)
	g.Publish(standby(snap("r1", "b", 100*s, 1*s)))
	clock.set(50*s, false)
	g.Publish(snap("r1", "a", 10*s, 500*s)) // an older run, and active
	clock.set(61*s, false)
	shows(t, "not refreshed", g, OverallUnknown, map[string]string{"r1": "b unknown"}, ReasonReplicaUnknown)
	clock.set(181*s, false) // the run started a second before the group heard of it
	shows(t, "not heard as active", g, OverallUnhealthy, map[string]string{"r1": "b unknown"},
		ReasonReplicaUnknown, ReasonNoActiveReplica)
}

func TestSnapshotAge(t *testing.T) { // WH-GRP-03, WH-TIME-03
	clock := &testClock{}
	g := newGroup(t, clock)
	g.Publish(snap("r1", "a", 0, 1*s))
	clock.set(maxAge, false)
	shows(t, "at the limit", g, OverallHealthy, map[string]string{"r1": "a healthy"})
	clock.set(maxAge+1, false)
	shows(t, "over it", g, OverallUnknown, map[string]string{"r1": "a unknown"}, ReasonReplicaUnknown)
}

func TestWorstMember(t *testing.T) { // WH-GRP-02
	order := []string{OverallHealthy, OverallStarting, OverallDegraded, OverallUnknown, OverallUnhealthy}
	for i, low := range order {
		for _, high := range order[i:] {
			for _, names := range [][2]string{{"r1", "r2"}, {"r2", "r1"}} {
				clock := &testClock{}
				g := newGroup(t, clock)
				publish := func(replica, state string) {
					next := snap(replica, "a", 0, 1*s)
					next.Overall = state
					g.Publish(next)
				}
				for k, state := range []string{low, high} {
					if state == OverallUnknown {
						publish(names[k], OverallHealthy) // and let it grow old
					}
				}
				clock.set(maxAge+1, false)
				for k, state := range []string{low, high} {
					if state != OverallUnknown {
						publish(names[k], state)
					}
				}
				if got := g.Assess().Overall; got != high {
					t.Errorf("%s and %s: %s", low, high, got)
				}
			}
		}
	}
}

// A report the group cannot read is never healthy. A choice, listed in
// README.md.
func TestReportWithUnusableValues(t *testing.T) {
	for name, spoil := range map[string]func(*Snapshot){
		"no overall":        func(n *Snapshot) { n.Overall = "" },
		"a newer overall":   func(n *Snapshot) { n.Overall = "critical" },
		"unknown overall":   func(n *Snapshot) { n.Overall = OverallUnknown },
		"not applicable":    func(n *Snapshot) { n.Overall = NotApplicable },
		"no ownership":      func(n *Snapshot) { n.Ownership = "" },
		"a newer ownership": func(n *Snapshot) { n.Ownership = "observer" },
	} {
		g := newGroup(t, &testClock{})
		g.Publish(snap("r1", "a", 0, 1*s))
		bad := snap("r2", "a", 0, 1*s)
		spoil(&bad)
		g.Publish(bad)
		shows(t, name, g, OverallUnknown,
			map[string]string{"r1": "a healthy", "r2": "a unknown"}, ReasonReplicaUnknown)
	}

	g := newGroup(t, &testClock{})
	g.Publish(Snapshot{})
	shows(t, "an empty snapshot", g, OverallUnknown, map[string]string{"": " unknown"}, ReasonReplicaUnknown)
}

func TestFinishedReplicasAreNotMembers(t *testing.T) { // WH-GRP-05
	clock := &testClock{}
	g := newGroup(t, clock)
	shows(t, "nothing published", g, OverallUnknown, map[string]string{})
	g.Publish(finished(snap("r1", "a", 0, 1*s), ProgressCompleted))
	g.Publish(finished(snap("r2", "a", 0, 1*s), ProgressDisabled))
	clock.set(time.Hour, false)
	shows(t, "only finished", g, OverallUnknown, map[string]string{})
}

func TestOwnerlessTime(t *testing.T) { // WH-GRP-06
	clock := &testClock{}
	ownerlessAt := func(name string, g *Group, deadline time.Duration) {
		t.Helper()
		for at, want := range map[time.Duration]bool{deadline: false, deadline + 1: true} {
			clock.set(at, false)
			if got := slices.Contains(g.Assess().Reasons, ReasonNoActiveReplica); got != want {
				t.Errorf("%s at %v: %v", name, at, got)
			}
		}
		clock.set(0, false)
	}

	// Never heard an active member: from the earliest run start.
	g := newGroup(t, clock)
	g.Publish(standby(snap("r1", "a", 0, 10*s))) // started at -10s here
	g.Publish(standby(snap("r2", "a", 0, 30*s))) // started at -30s here
	ownerlessAt("earliest start", g, ownerless-30*s)

	// Heard one: from then, though it has changed to standby since.
	g = newGroup(t, clock)
	clock.set(20*s, false)
	g.Publish(snap("r1", "a", 0, 1*s))
	clock.set(40*s, false)
	g.Publish(standby(snap("r1", "a", 0, 21*s)))
	ownerlessAt("last active", g, 20*s+ownerless)

	// A finished replica is not an active member (WH-GRP-05).
	g = newGroup(t, clock)
	g.Publish(standby(snap("r1", "a", 0, 1*s)))
	clock.set(100*s, false)
	g.Publish(finished(snap("r2", "a", 0, 1*s), ProgressCompleted))
	ownerlessAt("finished", g, ownerless-1*s)

	// An active member stays active for this rule when it is unknown.
	g = newGroup(t, clock)
	g.Publish(snap("r1", "a", 0, 1*s))
	g.Publish(standby(snap("r2", "a", 0, 1*s)))
	clock.set(time.Hour, false)
	shows(t, "active but old", g, OverallUnknown,
		map[string]string{"r1": "a unknown", "r2": "a unknown"}, ReasonReplicaUnknown)

	// A member is in standby however old its snapshot is.
	g.Forget("r1")
	shows(t, "standby and old", g, OverallUnhealthy, map[string]string{"r2": "a unknown"},
		ReasonReplicaUnknown, ReasonNoActiveReplica)
}

func TestForget(t *testing.T) { // WH-GRP-04
	clock := &testClock{}
	g := newGroup(t, clock)
	g.Publish(snap("r1", "b", 100*s, 20*s))
	g.Publish(snap("r2", "a", 0, 1*s))
	g.Forget("r1")
	shows(t, "forgotten", g, OverallHealthy, map[string]string{"r2": "a healthy"})
	g.Publish(snap("r1", "a", 10*s, 1*s)) // nothing is held to compare with
	shows(t, "back", g, OverallHealthy, map[string]string{"r1": "a healthy", "r2": "a healthy"})
}

// A choice, listed in README.md: what the group heard stays heard.
func TestForgetKeepsWhenAnActiveMemberWasHeard(t *testing.T) {
	clock := &testClock{}
	g := newGroup(t, clock)
	g.Publish(standby(snap("r2", "a", 0, 1*s)))
	clock.set(100*s, false)
	g.Publish(snap("r1", "a", 0, 1*s))
	g.Forget("r1")
	clock.set(100*s+ownerless, false)
	if got := g.Assess().Reasons; slices.Contains(got, ReasonNoActiveReplica) {
		t.Errorf("reasons %v", got)
	}
}

func TestGroupAssessmentSharesNothing(t *testing.T) { // WH-SAFE-03
	g := newGroup(t, &testClock{})
	g.Publish(snap("r1", "a", 0, 1*s))
	first := g.Assess()
	first.Members[0].State = OverallUnhealthy
	shows(t, "after a change to the copy", g, OverallHealthy, map[string]string{"r1": "a healthy"})
}

// The group's clock is read while it is locked, and a clock that panics leaves
// the group unlocked and unchanged (WH-SAFE-03, WH-SAFE-04).
func TestGroupClock(t *testing.T) {
	clock := &testClock{}
	g := newGroup(t, clock)
	g.Publish(snap("r1", "a", 0, 1*s))
	reads := 0
	clock.onRead = func() {
		reads++
		if g.mu.TryLock() {
			g.mu.Unlock()
			t.Error("the clock was read without the lock")
		}
	}
	g.Publish(snap("r1", "a", 0, 2*s))
	g.Assess()
	if reads != 2 {
		t.Errorf("%d reads", reads)
	}
	clock.onRead = nil

	for name, call := range map[string]func(){
		"publish": func() { g.Publish(standby(snap("r2", "a", 0, 1*s))) },
		"assess":  func() { g.Assess() },
	} {
		clock.set(0, true)
		func() {
			defer func() {
				if got := recover(); got != "clock failed" {
					t.Errorf("%s: recovered %v", name, got)
				}
			}()
			call()
		}()
		if !g.mu.TryLock() {
			t.Fatalf("%s: the group was left locked", name)
		}
		g.mu.Unlock()
		clock.set(0, false)
		shows(t, name, g, OverallHealthy, map[string]string{"r1": "a healthy"})
	}
}

// Run with -race. It cannot prove there is no race.
func TestGroupFromManyGoroutines(t *testing.T) { // WH-SAFE-03
	g := newGroup(t, SystemClock())
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for n := range 500 {
				replica := fmt.Sprint("r", (i+n)%3)
				next := snap(replica, fmt.Sprint(n%2), time.Duration(n)*s, time.Duration(i)*s)
				if n%3 == 0 {
					next = standby(next)
				}
				g.Publish(next)
				if n%7 == 0 {
					g.Forget(replica)
				}
				a := g.Assess()
				if (len(a.Members) == 0) != (a.Overall == OverallUnknown) ||
					!slices.IsSortedFunc(a.Members, func(x, y Member) int { return strings.Compare(x.Replica, y.Replica) }) {
					t.Errorf("an assessment of two moments: %+v", a)
					return
				}
			}
		})
	}
	wg.Wait()
}
