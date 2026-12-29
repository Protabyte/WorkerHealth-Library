# WorkerHealth

A background worker can keep sending heartbeats while its queue grows. This .NET 10 example reports liveness, readiness and progress separately through ASP.NET Core health checks.

## Source layout

Keep each implementation and its native build files under `src/<language>/`. Keep shared specifications, fixtures and verification tools outside the language directories.

Go consumers moving from the previous layout must update the import from `github.com/Protabyte/WorkerHealth-Library/go` to `github.com/Protabyte/WorkerHealth-Library/src/go`.

## Choose a language

All four experimental source previews implement worker monitoring and replica groups against the [0.2-draft behavior contract](docs/CONTRACT.md). The HTTP health checks and stalled-worker sample are specific to .NET. Run each check separately from the repository root.

| Source | Local checks |
| --- | --- |
| [.NET 10](src/csharp/) | `sh check.sh` runs the sample, adapter checks and eight regression cases |
| [Go 1.27](src/go/README.md) | `sh src/go/check.sh` includes the 114 shared cases, eight regressions and race checks |
| [Python](src/python/workerhealth.py) | `python3 -B verification/check.py python` and `python3 -B verification/edges.py` |
| [TypeScript](src/typescript/workerhealth.ts) | `python3 -B verification/check.py typescript` and `node verification/edges.mjs` |

See the [Python and TypeScript guide](verification/README.md) for supported runtimes and limits. Use snapshots from trusted monitors of the same worker. In Go, missing or unrecognized ownership makes a member unknown even when its reported state was unhealthy. Validate incoming ownership before aggregation. Python and TypeScript reject invalid ownership or overall state.

## Reproduce a stall

Run `sh check-sample.sh` from the repository root with the .NET 10 SDK and a POSIX shell. It builds the source and checks the output against a [sample transcript](samples/StalledWorker/expected.txt).

The [sample clock](samples/StalledWorker/Program.cs) advances eleven minutes in thirty-second steps. The worker keeps reporting two waiting items and claims none. Liveness and readiness stay healthy while progress becomes unhealthy. Completing an item restores progress.

The host sets the deadlines. The sample uses ten minutes without useful work. Choose thresholds for your own queue and keep the liveness endpoint separate from the progress check.

## Wire a worker

Create one monitor per loop and retain it for the life of the run. Register the same instance with the [ASP.NET Core adapter](src/csharp/Protabyte.WorkerHealth.HealthChecks/README.md). When an item finishes, report useful work before completing its cycle. The sample uses the following sequence for one successful pass.

```csharp
monitor.Heartbeat();
monitor.Demand(3);
var cycle = monitor.BeginCycle();
// After the worker has actually completed one item
cycle.UsefulWork(1);
cycle.Complete();
```

## Which signal should I use?

| Tag | Question | If the monitor cannot be read |
| --- | --- | --- |
| live | Is the loop alive? | Healthy |
| ready | Can it take work? | Unhealthy |
| progress | Is the worker making useful progress? | Unhealthy |

Filter the probe by tag. Combining all three for restart decisions can restart a live worker during a queue stall. Use a different run identifier on each process start. Keep identifying information out of check names.

## Before using the signals

- Send a heartbeat during long work. A cycle budget does not extend the heartbeat timeout.
- Give each restart a unique run ID. Reusing one can hide a failed restart behind a healthy group status.
- When host clocks move backward, a late report from a finished run can hide a newer run until its next report. Monitor missing processes separately. A group cannot detect a replica that never reported.
- Use the [decision notes](docs/DECISIONS.md) to interpret the identifiers in regression cases and source comments.

## Verify

Run `sh check.sh` to compare the sample transcript, check ASP.NET status mappings and run the [regression cases](fixtures/regression-cases.json). See the [behavior contract](docs/CONTRACT.md) for timing, recovery and replica rules. The sample snapshot is a regression reference. These local checks cover only part of the contract. They do not establish deployment readiness or certification under the [Protabyte specification](https://github.com/Protabyte/Specification-for-Autonomous-Systems).

[Feedback](CONTRIBUTING.md) · [Security](SECURITY.md) · [Attribution](NOTICE.md)

## License

[Apache License, Version 2.0](LICENSE) (SPDX `Apache-2.0`).
