## ADDED Requirements

### Requirement: Roll back to a kept release
The admin SHALL be able to roll back an app to any earlier successful deploy whose image is still kept and was built from the app's approved source. A rollback SHALL be queued as a deploy with trigger `rollback` that starts the target's image with no fetch and no build, passes the same start check, and moves traffic the same way as any deploy.

#### Scenario: Roll back to a previous release
- **WHEN** the admin picks an earlier successful deploy and chooses rollback
- **THEN** a deploy with trigger `rollback` naming that deploy appears, the target's image starts, traffic moves to it once it passes its start check, and the app answers with the target's commit

#### Scenario: Failed rollback
- **WHEN** a rollback's container fails its start check
- **THEN** the rollback fails at the starting step, the release that was live keeps serving, and the target's image is still kept

#### Scenario: No build
- **WHEN** a rollback runs
- **THEN** its log shows no fetch and no build, and BuildKit is not started

### Requirement: Values a rollback runs with
A rollback SHALL run with the runtime values its target deploy went live with, as the key service kept them. It SHALL NOT change the app's saved variables. Variables whose saved value differs from the live release's SHALL be shown as pending changes.

#### Scenario: Rollback after a variable change
- **WHEN** an app went live with `GREETING=hello`, the admin saved and deployed `GREETING=bye`, then rolls back to the first deploy
- **THEN** the app answers with `hello`, the variables section still shows `bye`, and `GREETING` is listed as a pending change

#### Scenario: Redeploy after a rollback
- **WHEN** the admin redeploys pending changes after a rollback
- **THEN** the app runs with the saved values

#### Scenario: Rollback of an app with no variables
- **WHEN** an app with no variables rolls back
- **THEN** it starts with only `PORT` set

### Requirement: Rollback refused
Tero SHALL refuse a rollback while the app has a deploy queued, building or starting; to a deploy that failed, is live, or whose image is no longer kept; and to a deploy built from another repository, branch or folder than the app's approved source. Repositories SHALL be compared by GitHub's repository id, so a rename keeps earlier releases available. The dashboard SHALL say which of these applies, and the agent SHALL check each again before starting anything.

#### Scenario: Deploy in progress
- **WHEN** the app has a deploy in progress
- **THEN** rollback is not offered, and a direct API call is refused with a message that a deploy is in progress

#### Scenario: Image no longer kept
- **WHEN** an earlier deploy's image has been pruned
- **THEN** the dashboard does not offer rollback to it, and says its image is no longer kept

#### Scenario: Repository renamed on GitHub
- **WHEN** the app's repository was renamed on GitHub after an earlier deploy and the admin approved the new name
- **THEN** rollback to that deploy is offered, and the app answers with that deploy's commit and values

#### Scenario: Built from another source
- **WHEN** a rollback is queued by writing the database for a deploy whose image records another repository id, branch or folder
- **THEN** it fails before any container starts and the live release keeps serving

#### Scenario: Image swapped in the database
- **WHEN** a rollback deploy's target row is rewritten to name another app's image
- **THEN** the rollback fails and no container starts

### Requirement: Fresh check on apps with sealed variables
On an app with a sealed variable, a rollback SHALL need a confirmed session, and the key service SHALL release the target's values only within 5 minutes of that confirmation.

#### Scenario: Rollback without a fresh check
- **WHEN** the admin rolls back an app with a sealed variable on a session confirmed more than 5 minutes ago
- **THEN** they are asked for their password and code before the rollback is queued

#### Scenario: Rollback queued by writing the database
- **WHEN** a rollback for an app with a sealed variable is queued with no approval in the key service
- **THEN** the key service refuses the values, the rollback fails with a reason, and the live release keeps serving

### Requirement: After a rollback
The app page SHALL say when the live release is a rollback, naming its commit, and that the next push or redeploy replaces it. Deploy on push SHALL keep working as set.

#### Scenario: Push after a rollback
- **WHEN** a commit is pushed to an app that was rolled back and has deploy on push on
- **THEN** that commit is built and goes live as usual
