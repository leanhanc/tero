## ADDED Requirements

### Requirement: Rollback events
The key service SHALL record each rollback approval, each release of a copy for a rollback and each such release refused for want of an approval, naming the app, the target deploy and the rollback deploy, and SHALL record when copies are dropped by pruning, a lost key or breach. No event SHALL hold a value.

#### Scenario: Rollback recorded
- **WHEN** the admin rolls back an app with variables
- **THEN** an event names the app and both deploys and holds no value
