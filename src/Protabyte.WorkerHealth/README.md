# Protabyte.WorkerHealth

Tells whether a background worker is alive, ready, making progress and recovering. A fresh heartbeat proves only that the loop runs: progress is judged from the passes the worker reports, the work it confirms and the queue it counts.

Start one `WorkerMonitor` for each loop with `WorkerMonitor.Start(identity, options, clock)`. In the loop call `Heartbeat`, `Demand` with the queue count (`null` when it cannot be read) and `BeginCycle`; end each pass with `Complete`, `NoWorkClaimed`, `Skip`, `Fail` or `Cancel`, and report finished work with `UsefulWork`. `Capture` gives the current answers. `WorkerGroup` combines the snapshots of replicas.

There are no default durations: all are chosen by the host.
