# Protabyte.WorkerHealth.HealthChecks

ASP.NET Core health checks for `Protabyte.WorkerHealth`.

`builder.Services.AddHealthChecks().AddWorkerHealth(monitor)` registers `<worker>:live`, `<worker>:ready` and `<worker>:progress`, tagged `live`, `ready` and `progress`. Give each tag its own endpoint, and point a restart probe at `live` only: an endpoint without a tag filter also fails while work is stalled. Lanes of one worker need a name each, as the second argument.

When the monitor cannot be read, `live` passes, so that nothing restarts on that account, and `ready` and `progress` fail.
