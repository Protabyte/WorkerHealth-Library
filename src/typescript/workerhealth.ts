// WorkerHealth 0.2-draft. All timestamps and durations are seconds.
const durations = [
  "heartbeatTimeout",
  "startupDeadline",
  "nextCycleDeadline",
  "cycleBudget",
  "maxCycleBudget",
  "usefulProgressDeadline",
  "demandMaxAge",
  "dependencyMaxAge",
] as const;
export type Options = Record<(typeof durations)[number], number> & {
  demandTracking: "tracked" | "none";
};
type Dependency = "healthy" | "unknown" | "unavailable" | "degraded";
type Cycle = {
  token: symbol;
  budget: number;
  start: number;
  useful: number;
  own: boolean;
};
type Recovery = {
  open: boolean;
  history: "known" | "unknown";
  openedAt?: number;
  cause?: string;
  failedCycles?: number;
  lastClosed?: { openedAt: number; closedAt: number; seconds: number };
};
type Host = {
  clock?: () => number;
  wall?: () => number;
  disabled?: boolean;
  worker?: string;
  seed?: { openedAt?: number; cause?: string };
};
export type Signal =
  | { op: "heartbeat" | "completed" | "stopping" }
  | { op: "ownership"; state: "active" | "standby" }
  | { op: "demand"; age?: number; count?: number | null }
  | { op: "dependency"; name: string; state: Dependency; required: boolean }
  | { op: "admission"; admitted: boolean }
  | { op: "startupFailed"; code?: string }
  | { op: "beginCycle"; budget?: number }
  | { op: "useful"; cycle: symbol; units: number }
  | {
      op: "endCycle";
      cycle: symbol;
      result:
        | "completed"
        | "noWorkClaimed"
        | "failed"
        | "skipped"
        | "cancelled";
      code?: string;
    };
const monotonic = () => performance.now() / 1000;
const valid = (v: unknown): v is string =>
  typeof v === "string" && /^[a-z0-9_.]{1,64}$/.test(v);
const safe = (v: unknown) => (valid(v) ? v : "unclassified");
function ticks(seconds: number) {
  const us = Math.round(seconds * 1_000_000);
  if (!Number.isSafeInteger(us)) throw new RangeError("seconds");
  return us;
}
function recoverySeconds(record: Recovery) {
  const r = structuredClone(record);
  if (r.openedAt != null) r.openedAt /= 1_000_000;
  if (r.lastClosed) {
    r.lastClosed.openedAt /= 1_000_000;
    r.lastClosed.closedAt /= 1_000_000;
    r.lastClosed.seconds /= 1_000_000;
  }
  return r;
}
function positive(n: number) {
  if (!Number.isFinite(n) || ticks(n) <= 0) throw new RangeError("duration");
}
export class Monitor {
  private readonly o: Options;
  private readonly clock: () => number;
  private readonly origin: number;
  private readonly wall: number;
  private readonly identity: { worker: string; replica: string; run: string };
  private readonly disabled: boolean;
  private started = false;
  private reported = false;
  private completed = false;
  private stopping = false;
  private failed = false;
  private refused = false;
  private standby = false;
  private alive = 0;
  private changed = 0;
  private active = 0;
  private confirmed = 0;
  private end = 0;
  private last?: number;
  private pending?: number;
  private observed = -Infinity;
  private count?: number | null;
  private cycle?: Cycle;
  private extension?: number;
  private seq = 0;
  private rejected = 0;
  private deps = new Map<
    string,
    { at: number; state: Dependency; required: boolean }
  >();
  private recovery: Recovery;
  static disabled(replica: string, host: Host = {}, run = "disabled") {
    return new Monitor(replica, run, undefined, { ...host, disabled: true });
  }
  constructor(
    replica: string,
    run: string,
    options: Options | undefined,
    host: Host = {},
  ) {
    if (!host.disabled) {
      if (
        !options ||
        options.cycleBudget > options.maxCycleBudget ||
        !["tracked", "none"].includes(options.demandTracking)
      )
        throw new RangeError("options");
      this.o = { ...options };
      for (const k of durations) {
        positive(options[k]);
        this.o[k] = ticks(options[k]);
      }
    } else this.o = Object.freeze({}) as Options;
    this.clock = host.clock ?? monotonic;
    this.origin = ticks(this.clock());
    this.wall = ticks(host.wall ? host.wall() : Date.now() / 1000);
    this.disabled = !!host.disabled;
    this.identity = { worker: host.worker ?? "worker", replica, run };
    const seed = this.disabled ? undefined : host.seed;
    this.recovery = { open: false, history: seed ? "known" : "unknown" };
    if (seed?.openedAt != null)
      this.open(ticks(seed.openedAt), safe(seed.cause));
  }
  private open(at: number, cause: string) {
    if (!this.recovery.open)
      Object.assign(this.recovery, {
        open: true,
        openedAt: at,
        cause,
        failedCycles: 0,
      });
  }
  private deadlines(): Record<string, number> {
    const o = this.o,
      c = this.cycle;
    if (!this.started)
      return {
        startup_deadline_exceeded: Math.max(
          o.startupDeadline,
          c && this.seq === 1 && c.budget ? c.useful + c.budget : 0,
        ),
      };
    if (this.reported) return {};
    if (this.standby)
      return { standby_not_confirmed: this.confirmed + o.nextCycleDeadline };
    const due: Record<string, number> = c
      ? { cycle_overrun: c.useful + (c.budget || o.cycleBudget) }
      : {
          next_cycle_overdue:
            Math.max(this.end, this.active) + o.nextCycleDeadline,
        };
    if (this.pending != null && o.demandTracking === "tracked") {
      const anchor = Math.max(this.pending, this.active, this.last ?? 0);
      due.no_useful_progress = Math.max(
        anchor + o.usefulProgressDeadline,
        c && this.extension === this.seq && c.budget ? c.start + c.budget : 0,
      );
    }
    return due;
  }
  private settle(t: number) {
    const late: string[] = [];
    if (this.completed || this.disabled || this.stopping) return late;
    let first = Infinity,
      cause = "";
    for (const [key, due] of Object.entries(this.deadlines())) {
      if (t <= due) continue;
      late.push(key);
      const at = Math.max(due, this.changed);
      if (at < first) {
        first = at;
        cause = key;
      }
    }
    if (cause) this.open(this.wall + first, cause);
    return late;
  }
  signal(e: { op: "beginCycle"; budget?: number }): symbol | undefined;
  signal(e: Signal): symbol | undefined;
  signal(e: Signal) {
    if (this.disabled) return;
    const t = ticks(this.clock()) - this.origin;
    this.settle(t);
    this.apply(t, e);
    this.changed = t;
    this.settle(t);
    return e.op === "beginCycle" ? this.cycle?.token : undefined;
  }
  private apply(t: number, e: Signal) {
    const c = this.cycle;
    switch (e.op) {
      case "heartbeat":
        this.alive = t;
        break;
      case "ownership":
        if (!["active", "standby"].includes(e.state))
          throw new RangeError("ownership");
        this.alive = t;
        if (e.state === "standby") {
          if (!this.standby) this.cycle = undefined;
          this.standby = this.started = true;
          this.reported = false;
          this.confirmed = t;
        } else if (this.standby) {
          this.standby = false;
          this.active = t;
          this.extension = c ? this.seq : undefined;
        }
        break;
      case "demand": {
        const age = ticks(e.age ?? 0);
        if (
          !Number.isFinite(age) ||
          (e.count != null && (!Number.isSafeInteger(e.count) || e.count < 0))
        )
          throw new RangeError("demand");
        if ((e.age ?? 0) < 0 || t - age < this.observed) {
          this.rejected++;
          return;
        }
        this.observed = t - age;
        this.count = e.count;
        if (e.count === 0) this.pending = undefined;
        else if (e.count && this.pending == null) {
          this.pending = t;
          this.extension = c ? this.seq : undefined;
        }
        break;
      }
      case "dependency":
        if (
          !valid(e.name) ||
          !["healthy", "degraded", "unknown", "unavailable"].includes(
            e.state,
          ) ||
          typeof e.required !== "boolean"
        )
          throw new RangeError("dependency");
        this.deps.set(e.name, { at: t, state: e.state, required: e.required });
        break;
      case "admission":
        this.refused = !e.admitted;
        break;
      case "startupFailed":
        this.reported = true;
        this.open(this.wall + t, safe(e.code));
        break;
      case "completed":
        this.completed = true;
        break;
      case "stopping":
        this.stopping = true;
        break;
      case "beginCycle": {
        const budget = ticks(e.budget ?? 0);
        if (!Number.isFinite(budget)) throw new RangeError("budget");
        this.seq++;
        this.alive = t;
        this.cycle = {
          token: Symbol(),
          budget: Math.max(0, Math.min(budget, this.o.maxCycleBudget)),
          start: c?.start ?? t,
          useful: c?.useful ?? t,
          own: false,
        };
        this.extension ??= this.seq;
        break;
      }
      case "useful":
      case "endCycle":
        if (!c || e.cycle !== c.token) {
          this.rejected++;
          return;
        }
        if (e.op === "useful") {
          if (!Number.isSafeInteger(e.units) || e.units < 0)
            throw new RangeError("units");
          this.alive = t;
          if (e.units) {
            c.own = true;
            this.last = c.useful = t;
            this.extension = this.seq;
          }
          return;
        }
        if (
          ![
            "completed",
            "noWorkClaimed",
            "failed",
            "skipped",
            "cancelled",
          ].includes(e.result)
        )
          throw new RangeError("result");
        this.alive = this.end = t;
        this.cycle = undefined;
        this.failed = e.result === "failed";
        if (this.failed) {
          this.open(this.wall + t, safe(e.code));
          this.recovery.failedCycles!++;
        }
        if (e.result === "completed" || e.result === "noWorkClaimed") {
          this.started = true;
          this.reported = false;
        }
        if (e.result === "completed" && c.own && this.recovery.open) {
          const openedAt = this.recovery.openedAt!,
            closedAt = this.wall + t;
          this.recovery = {
            open: false,
            history: this.recovery.history,
            lastClosed: {
              openedAt,
              closedAt,
              seconds: Math.max(0, closedAt - openedAt),
            },
          };
        }
        break;
      default:
        throw new RangeError("signal");
    }
  }
  capture() {
    const t = ticks(this.clock()) - this.origin,
      o = this.o,
      late = this.settle(t);
    const demand =
      !this.disabled && o.demandTracking === "none"
        ? "not_tracked"
        : this.count != null && t - this.observed <= o.demandMaxAge
          ? this.count
            ? "pending"
            : "empty"
          : "unknown";
    const dependencies: Record<string, Dependency> = Object.create(null);
    for (const [k, d] of this.deps)
      dependencies[k] = t - d.at <= o.dependencyMaxAge ? d.state : "unknown";
    const base = {
      identity: { ...this.identity },
      uptime: t / 1_000_000,
      capturedAt: (this.wall + t) / 1_000_000,
      ownership: this.standby ? "standby" : "active",
      dependencies,
      demand,
      pendingCount: demand === "pending" ? this.count : null,
      recovery: recoverySeconds(this.recovery),
      rejectedSignals: this.rejected,
    };
    if (this.disabled || this.completed) {
      const p = this.disabled ? "disabled" : "completed";
      return {
        ...base,
        progress: p,
        overall: "not_applicable",
        liveness: "not_applicable",
        readiness: "not_ready",
        notReadyReasons: [p],
        reasons: [] as string[],
        unresolved: false,
      };
    }
    const dead = t - this.alive > o.heartbeatTimeout;
    const p = this.stopping
      ? "stopping"
      : this.reported || late.includes("startup_deadline_exceeded")
        ? "startup_failed"
        : !this.started
          ? "starting"
          : late.length
            ? "stalled"
            : this.standby
              ? "standby"
              : this.cycle
                ? "active"
                : demand === "empty"
                  ? "idle"
                  : this.last != null &&
                      t - this.last <= o.usefulProgressDeadline
                    ? "active"
                    : demand === "pending"
                      ? "waiting"
                      : "unverified";
    const reasons = new Set(late),
      blocked = new Set<string>();
    if (["stopping", "starting", "startup_failed"].includes(p)) blocked.add(p);
    if (dead) {
      reasons.add("not_live");
      blocked.add("not_live");
    }
    if (this.reported && p === "startup_failed")
      reasons.add("startup_reported_failed");
    if (this.recovery.open) reasons.add("recovery_unconfirmed");
    if (this.failed) reasons.add("last_cycle_failed");
    if (this.refused) {
      reasons.add("admission_refused");
      blocked.add("admission_refused");
    }
    for (const [k, v] of Object.entries(dependencies)) {
      if (v !== "healthy") reasons.add("dependency_" + v);
      if (this.deps.get(k)?.required && ["unknown", "unavailable"].includes(v))
        blocked.add("dependency_" + v);
    }
    if (demand === "unknown" && p === "unverified")
      reasons.add("demand_unknown");
    if (this.stopping) reasons.add("stopping");
    const overall =
      dead || p === "startup_failed" || p === "stalled"
        ? "unhealthy"
        : reasons.size
          ? "degraded"
          : p === "starting"
            ? "starting"
            : "healthy";
    return {
      ...base,
      progress: p,
      overall,
      liveness: dead ? "not_live" : "live",
      readiness: blocked.size ? "not_ready" : "ready",
      notReadyReasons: [...blocked].sort(),
      reasons: [...reasons].sort(),
      unresolved: reasons.has("cycle_overrun"),
    };
  }
}
type Snapshot = ReturnType<Monitor["capture"]>;
const rank = ["healthy", "starting", "degraded", "unknown", "unhealthy"];
export class Group {
  private readonly age: number;
  private readonly deadline: number;
  private readonly clock: () => number;
  private active?: number;
  private held = new Map<
    string,
    { s: Snapshot; at: number; start: number; done: boolean }
  >();
  constructor(
    options: { snapshotMaxAge: number; ownerlessDeadline: number },
    clock = monotonic,
  ) {
    positive(options.snapshotMaxAge);
    positive(options.ownerlessDeadline);
    this.age = ticks(options.snapshotMaxAge);
    this.deadline = ticks(options.ownerlessDeadline);
    this.clock = clock;
  }
  forget(replica: string) {
    this.held.delete(replica);
  }
  publish(snapshot: Snapshot) {
    const at = ticks(this.clock()),
      s = structuredClone(snapshot),
      key = s.identity.replica;
    if (!["active", "standby"].includes(s.ownership))
      throw new RangeError("ownership");
    s.uptime = ticks(s.uptime);
    const done = ["completed", "disabled"].includes(s.progress),
      start = ticks(s.capturedAt) - s.uptime,
      old = this.held.get(key);
    if (done ? s.overall !== "not_applicable" : !rank.includes(s.overall))
      throw new RangeError("overall");
    if (
      old &&
      (old.s.identity.run === s.identity.run
        ? s.uptime <= old.s.uptime
        : !old.done && start <= old.start)
    )
      return;
    this.held.set(key, { s, at, start, done });
    if (!done && s.ownership === "active") this.active = at;
  }
  assess() {
    const t = ticks(this.clock()),
      replicas: Record<string, string> = Object.create(null),
      runs: Record<string, string> = Object.create(null),
      reasons: string[] = [];
    let worst = -1,
      earliest = Infinity,
      standby = true,
      unknown = false;
    for (const [key, { s, at, done }] of this.held) {
      if (done) continue;
      const level = t - at > this.age ? "unknown" : s.overall;
      replicas[key] = level;
      runs[key] = s.identity.run;
      worst = Math.max(worst, rank.indexOf(level));
      unknown ||= level === "unknown";
      earliest = Math.min(earliest, at - s.uptime);
      standby &&= s.ownership === "standby";
    }
    if (unknown) reasons.push("replica_unknown");
    if (
      worst >= 0 &&
      standby &&
      t - (this.active ?? earliest) > this.deadline
    ) {
      worst = 4;
      reasons.push("no_active_replica");
    }
    return { replicas, runs, overall: rank[worst] ?? "unknown", reasons };
  }
}
