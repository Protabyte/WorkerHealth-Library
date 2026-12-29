package workerhealth

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"testing"
	"time"
)

// The case runner. It plays the cases of a case file against the library.
// The public cases (public_cases_test.go) and the regression cases
// (regression_test.go) both use it.

// Every field of the file is listed, so that a misspelled one is refused.
type caseFile struct {
	ContractVersion string
	Status          string
	Semantics       []string
	Options         map[string]any
	Cases           []testCase
}

type testCase struct {
	ID                string
	Title             string
	Requirements      []string
	DependsOnDecision []string
	Options           map[string]any
	Events            []event
	Checks            []check
}

type event struct {
	At      float64
	Op      string
	Replica string
	Run     string
	Seed    *struct {
		OpenedAt *float64
		Cause    string
	}
	Cycle    string
	Budget   float64
	Units    int64
	Result   string
	Code     string
	State    string
	Count    *int64
	Age      float64
	Name     string
	Required bool
	Admitted bool
	Seconds  float64
	As       string // capture: the name to keep it under
	Snapshot string // publish: the name of a kept snapshot
}

type check struct {
	At      float64
	Replica string
	Expect  map[string]any
	Group   map[string]any
	index   int // place in the case's checks
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

type caseClock struct {
	now  *time.Duration
	jump *time.Duration
}

func (c caseClock) Now() time.Time           { return epoch.Add(*c.now + *c.jump) }
func (c caseClock) Monotonic() time.Duration { return *c.now }

func options(t *testing.T, base, over map[string]any) Options {
	t.Helper()
	all := map[string]any{}
	for k, v := range base {
		all[k] = v
	}
	for k, v := range over {
		all[k] = v
	}
	var o Options
	for name, value := range all {
		n, _ := value.(float64)
		d := seconds(n)
		switch name {
		case "heartbeatTimeout":
			o.HeartbeatTimeout = d
		case "startupDeadline":
			o.StartupDeadline = d
		case "nextCycleDeadline":
			o.NextCycleDeadline = d
		case "cycleBudget":
			o.CycleBudget = d
		case "maxCycleBudget":
			o.MaxCycleBudget = d
		case "usefulProgressDeadline":
			o.UsefulProgressDeadline = d
		case "demandMaxAge":
			o.DemandMaxAge = d
		case "dependencyMaxAge":
			o.DependencyMaxAge = d
		case "demandTracking":
			o.DemandTracking = DemandTracking(value.(string))
		case "snapshotMaxAge", "ownerlessDeadline": // of the group
		default:
			t.Fatalf("unknown option %q", name)
		}
	}
	return o
}

// run replays a case and returns what is wrong in the answers to the checks,
// each seeing every event at or before it. see, if set, is given every answer
// whole, before anything is compared.
func run(t *testing.T, f caseFile, c testCase, checks []check, see func(check, any)) []string {
	t.Helper()
	var now time.Duration
	var jump time.Duration // one wall clock for every replica of a case
	monitors := map[string]*Monitor{}
	cycles := map[string]*Cycle{}
	clock := caseClock{&now, &jump}
	kept := map[string]Snapshot{}
	group, err := NewGroup(duration(f, c, "snapshotMaxAge"), duration(f, c, "ownerlessDeadline"), clock)
	if err != nil {
		t.Fatalf("%s: %v", c.ID, err)
	}
	must := func(err error) {
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
	}

	apply := func(e event) {
		now = seconds(e.At)
		m := monitors[e.Replica]
		key := e.Replica + "/" + e.Cycle
		// The names the harness chooses, the same as in the C# runner.
		id := Identity{Worker: "worker", Replica: e.Replica, Run: e.Run}
		switch e.Op {
		case "start":
			var seed *RecoverySeed
			if e.Seed != nil {
				seed = &RecoverySeed{Cause: e.Seed.Cause}
				if e.Seed.OpenedAt != nil {
					seed.OpenedAt = epoch.Add(seconds(*e.Seed.OpenedAt))
				}
			}
			m, err := Start(id, options(t, f.Options, c.Options), clock, seed)
			must(err)
			monitors[e.Replica] = m
		case "disabled":
			id.Run = "disabled"
			m, err := Disabled(id, clock)
			must(err)
			monitors[e.Replica] = m
		case "heartbeat":
			m.Heartbeat()
		case "beginCycle":
			cycles[key] = m.BeginCycle(seconds(e.Budget))
		case "useful":
			must(cycles[key].UsefulWork(e.Units))
		case "endCycle":
			switch e.Result {
			case "completed":
				cycles[key].Complete()
			case "noWorkClaimed":
				cycles[key].NoWorkClaimed()
			case "skipped":
				cycles[key].Skip()
			case "failed":
				cycles[key].Fail(e.Code)
			case "cancelled":
				cycles[key].Cancel()
			default:
				t.Fatalf("%s: unknown result %q", c.ID, e.Result)
			}
		case "ownership":
			must(m.Ownership(Ownership(e.State)))
		case "demand":
			if e.Count == nil {
				m.DemandNotRead(seconds(e.Age))
			} else {
				must(m.Demand(*e.Count, seconds(e.Age)))
			}
		case "dependency":
			must(m.Dependency(e.Name, DependencyState(e.State), e.Required))
		case "admission":
			m.Admission(e.Admitted)
		case "startupFailed":
			m.StartupFailed(e.Code)
		case "stopping":
			m.Stopping()
		case "completed":
			m.Completed()
		case "wallClockJump":
			jump += seconds(e.Seconds)
		case "capture":
			kept[e.As] = m.Capture()
		case "publish":
			if e.Snapshot == "" {
				group.Publish(m.Capture())
				break
			}
			snapshot, ok := kept[e.Snapshot]
			if !ok {
				t.Fatalf("%s: no kept snapshot %q", c.ID, e.Snapshot)
			}
			group.Publish(snapshot)
		default:
			t.Fatalf("%s: unknown event %q", c.ID, e.Op)
		}
	}

	var wrong []string
	next := 0
	ordered := slices.Clone(checks)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].At < ordered[j].At })
	for _, k := range ordered {
		for next < len(c.Events) && c.Events[next].At <= k.At {
			apply(c.Events[next])
			next++
		}
		now = seconds(k.At)
		if k.Group != nil {
			assessment := group.Assess()
			if see != nil {
				see(k, assessment)
			}
			for name, want := range k.Group {
				if got := groupAnswer(t, assessment, name); !reflect.DeepEqual(got, normal(name, want)) {
					wrong = append(wrong, fmt.Sprintf("at %v group %s: got %v, want %v", k.At, name, got, want))
				}
			}
			continue
		}
		m := monitors[k.Replica]
		if m == nil {
			t.Fatalf("%s: no replica %q at %v", c.ID, k.Replica, k.At)
		}
		s := m.Capture()
		if see != nil {
			see(k, s)
		}
		for name, want := range k.Expect {
			got := answer(t, s, name)
			if !reflect.DeepEqual(got, normal(name, want)) {
				wrong = append(wrong, fmt.Sprintf("at %v %s: got %v, want %v", k.At, name, got, want))
			}
		}
	}
	return wrong
}

// duration is one of the group's options.
func duration(f caseFile, c testCase, name string) time.Duration {
	value, ok := c.Options[name]
	if !ok {
		value = f.Options[name]
	}
	n, _ := value.(float64)
	return seconds(n)
}

// groupAnswer gives one part of an assessment in the shape the case file uses.
func groupAnswer(t *testing.T, a GroupAssessment, name string) any {
	t.Helper()
	switch name {
	case "overall":
		return a.Overall
	case "reasons":
		out := append([]string{}, a.Reasons...)
		sort.Strings(out)
		return out
	case "replicas", "runs":
		out := map[string]any{}
		for _, m := range a.Members {
			out[m.Replica] = m.State
			if name == "runs" {
				out[m.Replica] = m.Run
			}
		}
		return out
	}
	t.Fatalf("unknown group expectation %q", name)
	return nil
}

// answer gives one part of a snapshot in the shape the case file uses.
func answer(t *testing.T, s Snapshot, name string) any {
	t.Helper()
	sorted := func(codes []string) []string {
		out := append([]string{}, codes...)
		sort.Strings(out)
		return out
	}
	at := func(v time.Time) float64 { return v.Sub(epoch).Seconds() }
	switch name {
	case "liveness":
		return s.Liveness
	case "readiness":
		return s.Readiness
	case "notReadyReasons":
		return sorted(s.NotReadyReasons)
	case "progress":
		return s.Progress
	case "overall":
		return s.Overall
	case "reasons":
		return sorted(s.Reasons)
	case "unresolved":
		return s.CauseUnresolved
	case "demand":
		return s.Demand.State
	case "pendingCount":
		if s.Demand.State != DemandPending {
			return nil
		}
		return float64(s.Demand.Count)
	case "rejectedSignals":
		return float64(s.RejectedSignals)
	case "dependencies":
		out := map[string]any{}
		for k, v := range s.Dependencies {
			out[k] = string(v)
		}
		return out
	case "recovery":
		r := s.Recovery
		out := map[string]any{"history": r.History, "open": r.Open}
		if r.Open {
			out["openedAt"] = at(r.OpenedAt)
			out["failedCycles"] = float64(r.FailedCycles)
			out["cause"] = r.Cause
		}
		if l := r.LastClosed; l != nil {
			out["lastClosed"] = map[string]any{
				"openedAt": at(l.OpenedAt), "closedAt": at(l.ClosedAt), "seconds": l.Duration.Seconds()}
		}
		return out
	}
	t.Fatalf("unknown expectation %q", name)
	return nil
}

// normal sorts the lists, which have no order (WH-OVR-05).
func normal(name string, want any) any {
	if name != "reasons" && name != "notReadyReasons" {
		return want
	}
	out := []string{}
	for _, v := range want.([]any) {
		out = append(out, v.(string))
	}
	sort.Strings(out)
	return out
}
