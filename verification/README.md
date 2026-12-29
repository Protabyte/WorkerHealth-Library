# WorkerHealth 0.2-draft experimental monitors

Python and TypeScript source previews implement worker monitoring and replica groups. Use the required options from [the contract](../docs/CONTRACT.md) in seconds. Give each restart a new run ID. Treat snapshots as private in-process data. Pass trusted snapshots from the same worker to one group. Keep a TypeScript monitor within one JavaScript isolate and serialize events from other threads through the host.

For a disabled worker, use `Monitor("replica1", disabled=True)` in Python or `Monitor.disabled("replica1")` in TypeScript. Neither needs timing options. Reports with unsupported ownership or overall state raise an error before group replacement. Handle input errors at the host boundary.

Supply finite seconds. Clocks, ages and budgets are rounded to integer microseconds at input, with ties toward positive infinity. Use durations of at least one microsecond. Equality is on time. Keep all microsecond values and arithmetic within the safe integer range in JavaScript, including wall times. JavaScript counts and units must be nonnegative safe integers. Keep host clocks monotonic and avoid reentrant callbacks.

With `src/python/` on the import path and a configured options dictionary, record a successful cycle as follows.

```python
from workerhealth import Monitor, Group

worker = Monitor("replica1", "run1", options)
cycle = worker.signal("beginCycle")
worker.signal("useful", cycle=cycle, units=1)
worker.signal("endCycle", cycle=cycle, result="completed")
group = Group(options)
group.publish(worker.capture())
print(group.assess()["overall"])
```

In TypeScript, use the same options with a literal demandTracking value.

```ts
import { Monitor, Group } from "../src/typescript/workerhealth.ts";

const worker = new Monitor("replica1", "run1", options);
const cycle = worker.signal({op: "beginCycle"});
if (cycle) {
  worker.signal({op: "useful", cycle, units: 1});
  worker.signal({op: "endCycle", cycle, result: "completed"});
}
const group = new Group(options);
group.publish(worker.capture());
console.log(group.assess().overall);
```

From the repository root with Python 3.10+ and Node with native TypeScript stripping (tested on Python 3.14 and Node 26), run the following.

```sh
python3 -B verification/check.py
python3 -B verification/edges.py
node verification/edges.mjs
tsc --strict --target ES2022 --module nodenext --noEmit src/typescript/workerhealth.ts
```

The [114 shared cases](../fixtures/cases.json) and [eight regressions](../fixtures/regression-cases.json) give 294 checks on each of two read schedules. The shared harness verifies fixture hashes, replays each history with all reads and again with isolated reads, and compares only fields specified by the oracle. It ignores reason order. The supplementary tests cover selected input, clock and isolation cases. These development tests do not establish independent verification, full rule coverage, thread safety, platform qualification or production readiness. No HTTP adapters, metrics exporters, package distribution or historical experiment are included in these additions.
