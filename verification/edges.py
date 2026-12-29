"""Supplementary checks for WH-OPT-01, WH-SAFE-01/04, WH-TIME-02/05 and WH-GRP-04."""
import json
import unittest
from check import ROOT, Group, Monitor

options = json.loads((ROOT / 'fixtures/cases.json').read_bytes())['options']


class Edges(unittest.TestCase):
    def test_validation(self):
        for bad in [0, -1, float('nan'), float('inf'), options['maxCycleBudget'] + 1]:
            with self.assertRaises(ValueError):
                Monitor('a', 'b', options | {'cycleBudget': bad})
        worker = Monitor('a', 'b', options)
        with self.assertRaises(ValueError):
            worker.signal('dependency', name='unsafe value', state='healthy', required=True)
        worker.signal('startupFailed', code='unsafe value')
        self.assertEqual(worker.capture()['recovery']['cause'], 'unclassified')

    def test_clock_and_isolation(self):
        error = RuntimeError('clock')
        def clock():
            if broken:
                raise error
            return 0
        broken = False
        worker = Monitor('a', 'b', options, clock=clock)
        before = worker.capture()
        broken = True
        with self.assertRaises(RuntimeError) as result:
            worker.signal('completed')
        self.assertIs(result.exception, error)
        broken = False
        self.assertEqual(before, worker.capture())
        worker.signal('demand', count=1)
        worker.signal('demand', count=0)
        self.assertEqual(worker.capture()['demand'], 'empty')
        group = Group(options, clock)
        group.publish(before)
        before['identity']['run'] = 'changed'
        self.assertEqual(group.assess()['runs'], {'a': 'b'})
        self.assertEqual(worker.capture()['identity']['run'], 'b')
        del before['ownership']
        with self.assertRaises(ValueError):
            group.publish(before)


    def test_disabled_and_invalid_reports(self):
        s = Monitor("r", disabled=True).capture()
        self.assertEqual((s["progress"], s["overall"], s["demand"], s["dependencies"],
                          s["recovery"]), ("disabled", "not_applicable", "unknown", {},
                                          {"open": False, "history": "unknown"}))
        g = Group(options, lambda: 0)
        w = Monitor("a", "one", options, clock=lambda: 0)
        w.signal("ownership", state="standby")
        s = w.capture()
        g.publish(s)
        g.publish(dict(s, identity=dict(s["identity"], replica="b"), overall="unhealthy"))
        for value in ["future", None]:
            bad = dict(s, identity=dict(s["identity"], replica="b"), uptime=1)
            if value is None:
                del bad["overall"]
            else:
                bad["overall"] = value
            with self.assertRaises(ValueError):
                g.publish(bad)
            self.assertEqual(g.assess()["overall"], "unhealthy")

    def test_boundaries(self):
        for duration in [.2, .7]:
            o = dict.fromkeys(["heartbeatTimeout", "startupDeadline", "snapshotMaxAge",
                               "ownerlessDeadline", "demandMaxAge", "dependencyMaxAge"], duration)
            now = 0
            w = Monitor("a", "one", options | o, clock=lambda: now)
            now = .1
            w.signal("heartbeat")
            w.signal("demand", count=1)
            w.signal("dependency", name="db", state="healthy", required=True)
            g = Group(options | o, lambda: now)
            g.publish(dict(w.capture(), ownership="standby", uptime=0))
            startup = Monitor("b", "two", options | o, clock=lambda: now)
            for offset in [-.000001, 0, .000001]:
                now = .1 + duration + offset
                s, a = w.capture(), g.assess()
                late = offset > 0
                self.assertEqual(s["liveness"] == "not_live", late)
                self.assertEqual(startup.capture()["progress"] == "startup_failed", late)
                self.assertEqual(s["dependencies"]["db"] == "unknown", late)
                self.assertEqual(s["demand"] == "unknown", late)
                self.assertEqual(a["replicas"]["a"] == "unknown", late)
                self.assertEqual("no_active_replica" in a["reasons"], late)


if __name__ == '__main__':
    unittest.main()
