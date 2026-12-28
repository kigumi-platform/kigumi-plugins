### Added

- **Go SDK:** `catalog.Reconcile` runs a plugin's loop over the catalog, and tries again soon after a failure. See [its guide](../sdk/docs/catalog.md#keep-in-step-with-the-catalog).

### Fixed

- **workflow-dagu, notifications:** the status of Workflows, schedules and notification policies shows within seconds of a start. After a busy start it could take a minute, and a workflow paused in that time wasn't reported.
- **workflows:** triggers read waiting events again after 5 seconds while the catalog starts, not after 30.
