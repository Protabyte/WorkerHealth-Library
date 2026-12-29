# WorkerHealth decision notes

The identifiers in the [regression cases](../fixtures/regression-cases.json) and source comments refer to these choices. The [behavior contract](CONTRACT.md) defines the rules.

| ID | Rule | Effect |
| --- | --- | --- |
| D-02 | WH-REC-03, WH-REC-04 | Recovery closes when a cycle completes after recording useful work. An empty pass leaves recovery open. |
| D-03 | Startup, section 5 | A first pass with a declared budget can extend the startup deadline while still within that budget. |
| D-04 | WH-GRP-06 | If all members remain on standby beyond the ownerless deadline, the group reports no active replica. |
| D-12 | WH-CYC-07 | The maximum cycle budget caps longer declarations. |
| D-16 | WH-PRG-01, WH-CYC-06 | Useful work from an abandoned cycle still counts within the same overrun window. |
| D-17 | WH-CYC-07 | A nonpositive declaration uses the configured cycle budget. |
| D-18 | WH-GRP-04 | A finished or disabled run gives way to any other run. Late reports and clock skew can hide a new run. |
| D-19 | WH-GRP-03, WH-GRP-06 | A stale active member becomes unknown but still counts as active for the ownership check. |
