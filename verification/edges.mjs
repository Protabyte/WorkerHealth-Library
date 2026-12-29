// WH-OPT-01, WH-SAFE-01/04, WH-TIME-02/05 and WH-GRP-04
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { Monitor, Group } from "../src/typescript/workerhealth.ts";
const { options } = JSON.parse(
  readFileSync(new URL("../fixtures/cases.json", import.meta.url)),
);
for (const cycleBudget of [0, -1, NaN, Infinity, options.maxCycleBudget + 1]) {
  assert.throws(
    () => new Monitor("a", "b", { ...options, cycleBudget }),
    RangeError,
  );
}
const error = new Error("clock");
let broken = false;
function clock() {
  if (broken) throw error;
  return 0;
}
const w = new Monitor("a", "b", options, { clock });
const before = w.capture();
broken = true;
assert.throws(
  () => w.signal({ op: "completed" }),
  (e) => e === error,
);
broken = false;
assert.deepEqual(w.capture(), before);
w.signal({ op: "demand", count: 1 });
w.signal({ op: "demand", count: 0 });
assert.equal(w.capture().demand, "empty");
const group = new Group(options, clock);
group.publish(before);
before.identity.run = "changed";
assert.equal(group.assess().runs.a, "b");
assert.equal(w.capture().identity.run, "b");
delete before.ownership;
assert.throws(() => group.publish(before), RangeError);
assert.throws(
  () =>
    w.signal({
      op: "dependency",
      name: "unsafe value",
      state: "healthy",
      required: true,
    }),
  RangeError,
);
w.signal({ op: "startupFailed", code: "unsafe value" });
assert.equal(w.capture().recovery.cause, "unclassified");
const disabled = Monitor.disabled("r").capture();
assert.deepEqual(
  [
    disabled.progress,
    disabled.overall,
    disabled.demand,
    Object.keys(disabled.dependencies),
    disabled.recovery,
  ],
  [
    "disabled",
    "not_applicable",
    "unknown",
    [],
    { open: false, history: "unknown" },
  ],
);
const peer = new Monitor("a", "one", options, { clock });
peer.signal({ op: "ownership", state: "standby" });
const g = new Group(options, clock),
  s = peer.capture();
g.publish(s);
const b = {
  ...s,
  identity: { ...s.identity, replica: "b" },
  overall: "unhealthy",
};
g.publish(b);
for (const value of ["future", undefined]) {
  const bad = { ...b, uptime: 1, overall: value };
  if (value === undefined) delete bad.overall;
  assert.throws(() => g.publish(bad), RangeError);
  assert.equal(g.assess().overall, "unhealthy");
}
for (const d of [0.2, 0.7]) {
  const o = {
    ...options,
    heartbeatTimeout: d,
    startupDeadline: d,
    snapshotMaxAge: d,
    ownerlessDeadline: d,
    demandMaxAge: d,
    dependencyMaxAge: d,
  };
  let now = 0;
  const clock = () => now;
  const w = new Monitor("a", "one", o, { clock });
  now = 0.1;
  w.signal({ op: "heartbeat" });
  w.signal({ op: "demand", count: 1 });
  w.signal({ op: "dependency", name: "db", state: "healthy", required: true });
  const g = new Group(o, clock);
  g.publish({ ...w.capture(), ownership: "standby", uptime: 0 });
  const startup = new Monitor("b", "two", o, { clock });
  for (const offset of [-0.000001, 0, 0.000001]) {
    now = 0.1 + d + offset;
    const s = w.capture(),
      a = g.assess(),
      late = offset > 0;
    assert.equal(s.liveness === "not_live", late);
    assert.equal(startup.capture().progress === "startup_failed", late);
    assert.equal(s.dependencies.db === "unknown", late);
    assert.equal(s.demand === "unknown", late);
    assert.equal(a.replicas.a === "unknown", late);
    assert.equal(a.reasons.includes("no_active_replica"), late);
  }
}
