import { readFileSync } from "node:fs";
import { Monitor, Group } from "../src/typescript/workerhealth.ts";
function replay({ options, steps }) {
  let now = 0,
    jump = 0;
  const clock = () => now,
    wall = () => now + jump,
    group = new Group(options, clock);
  const workers = new Map(),
    cycles = new Map(),
    kept = new Map(),
    answers = [];
  for (const e of steps) {
    now = e.at;
    const r = e.replica,
      w = workers.get(r),
      key = JSON.stringify([r, e.cycle]);
    switch (e.op) {
      case "wallClockJump":
        jump += e.seconds;
        break;
      case "start":
      case "disabled":
        workers.set(
          r,
          new Monitor(
            r,
            e.run ?? "disabled",
            e.op === "disabled" ? undefined : options,
            {
              clock,
              wall,
              disabled: e.op === "disabled",
              seed: e.seed,
            },
          ),
        );
        break;
      case "group":
        answers.push(group.assess());
        break;
      case "read":
        answers.push(w.capture());
        break;
      case "capture":
        kept.set(e.as, w.capture());
        break;
      case "publish":
        group.publish("snapshot" in e ? kept.get(e.snapshot) : w.capture());
        break;
      case "beginCycle":
        cycles.set(key, [w, w.signal(e)]);
        break;
      case "endCycle":
      case "useful": {
        const [worker, cycle] = cycles.get(key);
        worker.signal({ ...e, cycle });
        break;
      }
      default:
        w.signal(e);
    }
  }
  return answers;
}
console.log(JSON.stringify(JSON.parse(readFileSync(0, "utf8")).map(replay)));
