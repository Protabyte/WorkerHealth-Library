"""One frozen oracle for both bindings. Subjects receive no expected answers."""
import hashlib
import json
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT/'src'/'python'))
from workerhealth import Monitor, Group


def replay(job):
    now = jump = 0
    clock = lambda: now
    group = Group(job['options'], clock)
    workers, cycles, kept = {}, {}, {}
    answers = []
    for step in job['steps']:
        e = step.copy()
        now, op, r = e.pop('at'), e.pop('op'), e.pop('replica', None)
        if op == 'wallClockJump':
            jump += e['seconds']
        elif op in ('start','disabled'):
            workers[r] = Monitor(r, e.get('run','disabled'), None if op=='disabled' else job['options'], clock=clock,
                wall=lambda: now+jump, disabled=op=='disabled', seed=e.get('seed'))
        elif op == 'group': answers.append(group.assess())
        elif op == 'read': answers.append(workers[r].capture())
        elif op == 'capture': kept[e['as']] = workers[r].capture()
        elif op == 'publish': group.publish(kept[e['snapshot']] if 'snapshot' in e else workers[r].capture())
        elif op == 'beginCycle':
            key = r, e.pop('cycle')
            cycles[key] = workers[r], workers[r].signal(op, **e)
        elif op in ('endCycle','useful'):
            worker, token = cycles[r,e.pop('cycle')]
            worker.signal(op, cycle=token, **e)
        else: workers[r].signal(op, **e)
    return answers


def compare(expected, actual):
    for key, value in expected.items():
        if key not in actual: yield key, value, '<missing>'; continue
        got = actual[key]
        if key in ('reasons','notReadyReasons'):
            value, got = sorted(value), sorted(got)
        if json.dumps(value,sort_keys=True) != json.dumps(got,sort_keys=True):
            yield key, value, got


def verify(lang):
    jobs, oracle = [], []
    pins = [('cases','d0c14c373e2d60a7c580671674f02073ccd061bf4c7fefc252072e666b2cf7ec'),
            ('regression-cases','9ed0f253a2d16236186a64d2b3fe0063815a0178acf9625375b8fb23d9c72b5f')]
    for source,digest in pins:
        raw = (ROOT/'fixtures'/f'{source}.json').read_bytes()
        if hashlib.sha256(raw).hexdigest()!=digest: raise ValueError('fixture pin changed')
        data = json.loads(raw)
        for c in data['cases']:
            checks = sorted(c['checks'],key=lambda x:x['at'])
            for batch in [checks]+[[v] for v in checks]:
                steps = list(c['events']) + [dict(at=v['at'],op='group' if 'group' in v else 'read',
                                                   replica=v.get('replica')) for v in batch]
                jobs.append(dict(steps=sorted([e for e in steps if e['at']<=batch[-1]['at']],key=lambda e:e['at']),
                                 options=data['options']|c.get('options',{})))
                oracle.append((c['id'],batch))
    if lang=='python': results = list(map(replay,jobs))
    elif lang=='typescript':
        results = json.loads(subprocess.check_output(['node',str(ROOT/'verification/replay.mjs')],
                                                      input=json.dumps(jobs).encode(),timeout=45))
    else: raise ValueError(lang)
    n = failures = 0
    for (case,checks),answers in zip(oracle,results,strict=True):
        for check,answer in zip(checks,answers,strict=True):
            n += 1
            for issue in compare(check.get('group',check.get('expect')),answer):
                if failures<10: print(case,check['at'],issue)
                failures += 1
    print(lang, n, 'observations,', failures, 'differences')
    if failures or n!=588: raise SystemExit(1)


if __name__=='__main__':
    for language in sys.argv[1:] or ['python','typescript']: verify(language)
