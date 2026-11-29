## ADDED Requirements

### Requirement: Rollback events
The key service SHALL record each rollback approval and each release of a copy for a rollback, naming the app, the target deploy and the rollback deploy, and SHALL record when copies are dropped by pruning, rotation or breach. No event SHALL hold a value.

#### Scenario: Rollback recorded
- **WHEN** the admin rolls back an app with variables
- **THEN** an event names the app and both deploys and holds no value
