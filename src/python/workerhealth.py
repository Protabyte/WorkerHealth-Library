"""WorkerHealth 0.2-draft. Durations and timestamps are in seconds."""
import re
import time
from copy import deepcopy
from math import isfinite
from threading import RLock

DURATIONS = ("heartbeatTimeout", "startupDeadline", "nextCycleDeadline",
             "cycleBudget", "maxCycleBudget", "usefulProgressDeadline",
             "demandMaxAge", "dependencyMaxAge")
CODE = re.compile(r"[a-z0-9_.]{1,64}")
RANK = ("healthy", "starting", "degraded", "unknown", "unhealthy")


def ticks(seconds):
    if type(seconds) not in (float, int) or not isfinite(seconds):
        raise ValueError("seconds")
    us = seconds * 1_000_000
    return int(us // 1) + int(us % 1 >= 0.5)


def seconds(us):
    return us // 1_000_000 if us % 1_000_000 == 0 else us / 1_000_000


def recovery_seconds(record):
    result = deepcopy(record)
    if result["open"]:
        result["openedAt"] = seconds(result["openedAt"])
    if "lastClosed" in result:
        result["lastClosed"] = {k: seconds(v) for k, v in result["lastClosed"].items()}
    return result


def validate(options, keys):
    for key in keys:
        value = options.get(key)
        if type(value) not in (int, float) or not isfinite(value) or ticks(value) <= 0:
            raise ValueError(key)


def safe_code(value):
    return value if isinstance(value, str) and CODE.fullmatch(value) else "unclassified"


class Monitor:
    def __init__(self, replica, run="disabled", options=None, *, clock=time.monotonic, wall=time.time,
                 seed=None, disabled=False, worker="worker"):
        self.o = {}
        if not disabled:
            self.o = dict(options or {})
            validate(self.o, DURATIONS)
            if self.o["cycleBudget"] > self.o["maxCycleBudget"] or self.o.get("demandTracking") not in ("tracked", "none"):
                raise ValueError("invalid worker options")
            self.o.update({k: ticks(self.o[k]) for k in DURATIONS})
        self._lock = RLock()
        self.clock, self.origin, self.wall = clock, ticks(clock()), ticks(wall())
        self.identity = dict(worker=worker, replica=replica, run=run)
        self.disabled = disabled
        if disabled:
            seed = None
        self.started = self.reported = self.stopping = self.completed = False
        self.refused = self.failed = self.standby = False
        self.alive = self.changed = self.active = self.confirmed = self.end = 0
        self.last = self.pending = self.observed = self.count = None
        self.cycle = self.extension = None
        self.rejected = self.seq = 0
        self.deps = {}
        self.recovery = dict(open=False, history="unknown" if seed is None else "known")
        if seed and seed.get("openedAt") is not None:
            self._open(ticks(seed["openedAt"]), safe_code(seed.get("cause")))

    def _open(self, at, code):
        if not self.recovery["open"]:
            self.recovery.update(open=True, openedAt=at, cause=code, failedCycles=0)

    def _deadlines(self):
        o, c = self.o, self.cycle
        if not self.started:
            due = o["startupDeadline"]
            if c and self.seq == 1 and c["budget"]:
                due = max(due, c["useful"] + c["budget"])
            return {"startup_deadline_exceeded": due}
        if self.reported:
            return {}
        if self.standby:
            return {"standby_not_confirmed": self.confirmed + o["nextCycleDeadline"]}
        if c:
            deadlines = {"cycle_overrun": c["useful"] + (c["budget"] or o["cycleBudget"])}
        else:
            deadlines = {"next_cycle_overdue": max(self.end, self.active) + o["nextCycleDeadline"]}
        if self.pending is not None and o["demandTracking"] == "tracked":
            due = max(self.pending, self.active, self.last or 0) + o["usefulProgressDeadline"]
            if c and self.extension == self.seq and c["budget"]:
                due = max(due, c["start"] + c["budget"])
            deadlines["no_useful_progress"] = due
        return deadlines

    def _settle(self, t):
        if self.completed or self.disabled or self.stopping:
            return []
        late = {k: max(self.changed, v) for k, v in self._deadlines().items() if t > v}
        if late:
            first = min(late, key=late.get)
            self._open(self.wall + late[first], first)
        return list(late)

    def signal(self, op, **e):
        """beginCycle returns a token. Pass it as cycle to useful and endCycle."""
        with self._lock:
            if self.disabled:
                return None
            t = ticks(self.clock()) - self.origin
            self._settle(t)
            self._apply(t, op, e)
            self.changed = t
            self._settle(t)
            return self.cycle["token"] if op == "beginCycle" else None

    def _apply(self, t, op, e):
        if op == "heartbeat":
            self.alive = t
        elif op == "ownership":
            if e["state"] not in ("standby", "active"):
                raise ValueError("ownership")
            self.alive = t
            if e["state"] == "standby":
                if not self.standby:
                    self.cycle = None
                self.standby = self.started = True
                self.reported, self.confirmed = False, t
            elif self.standby:
                self.standby, self.active = False, t
                self.extension = self.seq if self.cycle else None
        elif op == "demand":
            age, count = e.get("age", 0), e.get("count")
            if count is not None and (type(count) is not int or count < 0):
                raise ValueError("count")
            if not isfinite(age):
                raise ValueError("age")
            negative = age < 0
            age = ticks(age)
            if negative or (self.observed is not None and t-age < self.observed):
                self.rejected += 1
                return
            self.observed, self.count = t-age, count
            if count == 0:
                self.pending = None
            elif count and self.pending is None:
                self.pending = t
                self.extension = self.seq if self.cycle else None
        elif op == "dependency":
            if type(e["required"]) is not bool or not CODE.fullmatch(e["name"]) or e["state"] not in ("healthy","unavailable","unknown","degraded"):
                raise ValueError("dependency")
            self.deps[e["name"]] = (t, e["state"], e["required"])
        elif op == "admission":
            self.refused = not e["admitted"]
        elif op == "startupFailed":
            self.reported = True
            self._open(self.wall+t, safe_code(e.get("code")))
        elif op == "stopping":
            self.stopping = True
        elif op == "completed":
            self.completed = True
        elif op == "beginCycle":
            old = self.cycle or {}
            if not isfinite(e.get("budget", 0)):
                raise ValueError("budget")
            budget = max(0, min(ticks(e.get("budget", 0)), self.o["maxCycleBudget"]))
            self.seq += 1
            self.alive = t
            self.cycle = dict(token=object(), budget=budget, own=False,
                              start=old.get("start", t), useful=old.get("useful", t))
            if self.extension is None:
                self.extension = self.seq
        elif op in ("useful", "endCycle"):
            c = self.cycle
            if not c or c["token"] is not e["cycle"]:
                self.rejected += 1
                return
            if op == "useful":
                if type(e["units"]) is not int or e["units"] < 0:
                    raise ValueError("units")
                self.alive = t
                if e["units"]:
                    self.last = c["useful"] = t
                    c["own"], self.extension = True, self.seq
                return
            result = e["result"]
            if result not in ("completed","noWorkClaimed","skipped","failed","cancelled"):
                raise ValueError("result")
            self.alive = self.end = t
            self.failed, self.cycle = result == "failed", None
            if self.failed:
                self._open(self.wall+t, safe_code(e.get("code")))
                self.recovery["failedCycles"] += 1
            if result in ("completed", "noWorkClaimed"):
                self.started, self.reported = True, False
            if result == "completed" and c["own"] and self.recovery["open"]:
                a, b = self.recovery["openedAt"], self.wall+t
                self.recovery = dict(open=False, history=self.recovery["history"],
                                     lastClosed=dict(openedAt=a, closedAt=b, seconds=max(0,b-a)))
        else:
            raise ValueError("unknown signal")

    def capture(self):
        with self._lock:
            return self._snapshot(ticks(self.clock()) - self.origin)

    def _snapshot(self, t):
        o, late = self.o, self._settle(t)
        demand = "unknown"
        if not self.disabled and o["demandTracking"] == "none":
            demand = "not_tracked"
        elif self.count is not None and t-self.observed <= o["demandMaxAge"]:
            demand = "pending" if self.count else "empty"
        deps = {k: s if t-a <= o["dependencyMaxAge"] else "unknown"
                for k,(a,s,_) in self.deps.items()}
        s = dict(identity=dict(self.identity), uptime=seconds(t), capturedAt=seconds(self.wall+t),
                 ownership="standby" if self.standby else "active",
                 dependencies=deps, demand=demand, pendingCount=self.count if demand=="pending" else None,
                 recovery=recovery_seconds(self.recovery), rejectedSignals=self.rejected)
        if self.disabled or self.completed:
            p = "disabled" if self.disabled else "completed"
            return dict(s, progress=p, overall="not_applicable", liveness="not_applicable",
                        readiness="not_ready", notReadyReasons=[p], reasons=[], unresolved=False)
        dead = t-self.alive > o["heartbeatTimeout"]
        if self.stopping: p = "stopping"
        elif self.reported or "startup_deadline_exceeded" in late: p = "startup_failed"
        elif not self.started: p = "starting"
        elif late: p = "stalled"
        elif self.standby: p = "standby"
        elif self.cycle: p = "active"
        elif demand == "empty": p = "idle"
        elif self.last is not None and t-self.last <= o["usefulProgressDeadline"]: p = "active"
        elif demand == "pending": p = "waiting"
        else: p = "unverified"
        blocked = [p] if p in ("stopping","startup_failed","starting") else []
        reasons = set(late)
        if dead:
            reasons.add("not_live")
            blocked.append("not_live")
        if self.reported and p == "startup_failed": reasons.add("startup_reported_failed")
        if self.recovery["open"]: reasons.add("recovery_unconfirmed")
        if self.failed: reasons.add("last_cycle_failed")
        if self.refused:
            reasons.add("admission_refused")
            blocked.append("admission_refused")
        for k,v in deps.items():
            if v != "healthy": reasons.add("dependency_"+v)
            if self.deps[k][2] and v in ("unknown","unavailable"): blocked.append("dependency_"+v)
        if demand == "unknown" and p == "unverified": reasons.add("demand_unknown")
        if self.stopping: reasons.add("stopping")
        overall = ("unhealthy" if dead or p in ("startup_failed","stalled") else
                   "degraded" if reasons else "starting" if p=="starting" else "healthy")
        return dict(s, progress=p, overall=overall, liveness="not_live" if dead else "live",
                    readiness="not_ready" if blocked else "ready", notReadyReasons=sorted(set(blocked)),
                    reasons=sorted(reasons), unresolved="cycle_overrun" in reasons)


class Group:
    def __init__(self, options, clock=time.monotonic):
        validate(options, ("snapshotMaxAge","ownerlessDeadline"))
        self.age, self.deadline = ticks(options["snapshotMaxAge"]), ticks(options["ownerlessDeadline"])
        self.clock, self._lock, self.held, self.active = clock, RLock(), {}, None

    def forget(self, replica):
        with self._lock:
            self.held.pop(replica, None)

    def publish(self, snapshot):
        with self._lock:
            t, s = ticks(self.clock()), deepcopy(snapshot)
            if s.get("ownership") not in ("active", "standby"):
                raise ValueError("ownership")
            key = s["identity"]["replica"]
            done = s["progress"] in ("completed","disabled")
            if s.get("overall") not in (("not_applicable",) if done else RANK):
                raise ValueError("overall")
            s["uptime"] = ticks(s["uptime"])
            start = ticks(s["capturedAt"])-s["uptime"]
            if key in self.held:
                old, _, prior, finished = self.held[key]
                if old["identity"]["run"] == s["identity"]["run"]:
                    if s["uptime"] <= old["uptime"]: return
                elif not finished and start <= prior: return
            self.held[key] = (s,t,start,done)
            if not done and s["ownership"]=="active": self.active = t

    def assess(self):
        with self._lock:
            t = ticks(self.clock())
            members = {k:(s,a) for k,(s,a,_,done) in self.held.items() if not done}
            states = {k:("unknown" if t-a > self.age else s["overall"]) for k,(s,a) in members.items()}
            result = dict(replicas=states, runs={k:s["identity"]["run"] for k,(s,_) in members.items()},
                          overall=max(states.values(),key=RANK.index,default="unknown"), reasons=[])
            if "unknown" in states.values(): result["reasons"].append("replica_unknown")
            if members and all(s["ownership"]=="standby" for s,_ in members.values()):
                since = self.active if self.active is not None else min(a-s["uptime"] for s,a in members.values())
                if t-since > self.deadline:
                    result["overall"] = "unhealthy"
                    result["reasons"].append("no_active_replica")
            return result
