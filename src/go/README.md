# WorkerHealth in Go

A Go version of the worker monitor and the replica group. It reports liveness, readiness and progress separately, as the [behavior contract](../../docs/CONTRACT.md) describes them (version 0.2-draft, sections 2 to 12). Standard library only.

This is an experimental source preview. It has no health check adapter and no sample. The ASP.NET Core adapter and the stalled-worker sample in this repository are .NET only.

## Wire a worker

Create one monitor per loop and keep it for the life of the run. When an item finishes, report useful work before completing its cycle.

```go
import workerhealth "github.com/Protabyte/WorkerHealth-Library/src/go"

monitor, err := workerhealth.Start(
	workerhealth.Identity{Worker: "mailer", Replica: "mailer-1", Run: runID},
	options, workerhealth.SystemClock(), nil)
if err != nil {
	return err
}

monitor.Heartbeat()
if err := monitor.Demand(3, 0); err != nil { // three items waiting, read just now
	return err
}
cycle := monitor.BeginCycle(0) // 0: no budget declared for this pass
// After the worker has actually completed one item
if err := cycle.UsefulWork(1); err != nil {
	return err
}
cycle.Complete()

snapshot := monitor.Capture() // Liveness, Readiness, Progress, Overall, Reasons
```

The host sets the deadlines in `Options`. The contract says what each one means. Use a different `Run` on each process start.

For several replicas of one worker, give each replica's snapshots to a group and read its assessment.

```go
group, err := workerhealth.NewGroup(snapshotMaxAge, ownerlessDeadline, workerhealth.SystemClock())
if err != nil {
	return err
}
group.Publish(snapshot)
assessment := group.Assess() // Overall, Members, Reasons
```

This interface is proposed and may change. It is not part of the contract.

## Before using the signals

The notes under the same heading in the [repository README](../../README.md) come from the contract and its [decision notes](../../docs/DECISIONS.md), which this version follows. These are specific to Go.

- A caller error is a returned `error`. The signal then has no effect.
- A `Clock` must not call back into the monitor or group that reads it. Each has one mutex, and it is not re-entrant.
- If the clock panics, the panic reaches the caller unchanged. The signal has no effect and the monitor stays usable.
- Recorded times are UTC. Elapsed time comes from `Clock.Monotonic` alone.
- A group shows a member as `unknown` when its snapshot is too old, or when it carries an overall value or an ownership the group does not know. That includes a member that reported `unhealthy`. Alert on `unknown` as well as on `unhealthy`.

## Choices the contract leaves open

The contract leaves these open. The code makes the choice shown, and a later contract version would have to decide them.

| Question | Choice here |
|---|---|
| Does a disabled replica count the signals it ignores as rejected? | No |
| The contract sets the pattern for dependency names, not what happens to another name | A caller error; nothing is stored |
| The startup deadline passes while the replica is stopping or completed: is recovery opened? | No |
| A recovery seed's cause does not match the pattern | `unclassified` |
| Does forgetting a replica also forget that the group heard from it while it was active? | No |
| A group is given snapshots of different workers | Not checked. Replicas are told apart by replica name, so two workers with one replica name hide each other |
| A group is given an overall value or an ownership it does not know, or none | That member is `unknown`, with `replica_unknown` |

## Verify

Run `sh check.sh` from this folder, or `GO=/path/to/go sh check.sh`. It needs Go 1.27 and downloads nothing. It checks formatting, runs `go vet`, runs the tests, and runs them again with the race detector, which needs a C compiler.

The tests include the [114 shared cases](../../fixtures/cases.json) with 276 checks and the [regression cases](../../fixtures/regression-cases.json): 8 cases with 18 checks, each case in order and again each check alone. These local checks cover only part of the contract. They do not establish deployment readiness or certification under the [Protabyte specification](https://github.com/Protabyte/Specification-for-Autonomous-Systems).

## License

[Apache License, Version 2.0](../../LICENSE) (SPDX `Apache-2.0`).
