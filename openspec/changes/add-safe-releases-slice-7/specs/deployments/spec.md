## ADDED Requirements

### Requirement: Old release keeps serving until the new one is ready
For a web app with "Run old and new releases together during deploys" on, every request during a deploy or rollback SHALL be answered by either the old or the new release.

#### Scenario: Requests during a deploy
- **WHEN** a web app is redeployed while a client sends requests throughout
- **THEN** every request gets a response from the old or the new release, and none is refused or answered by the not-deployed page

### Requirement: Deploy history
The dashboard SHALL list each app's deploys newest first with commit, message, trigger, state, start time and duration, and for a rollback, the deploy it rolled back to. Each successful deploy SHALL say whether it can be rolled back to and, when not, why.

#### Scenario: View history
- **WHEN** the admin opens an app with several deploys
- **THEN** each shows those fields, and a finished deploy's duration is the time from when it started building or restarting to when it went live or failed

#### Scenario: Deploy in progress
- **WHEN** a deploy is building
- **THEN** its duration counts up

### Requirement: Image retention
Retiring a release SHALL keep its image. Tero SHALL keep the images of each app's most recent successful releases, as many as the "Releases kept for rollback" setting says (3 unless changed), the live one included, and SHALL remove every other image of the app after each deploy goes live and when the agent starts. A failed deploy's image SHALL be removed when it fails. Tero SHALL never remove the live image or the image of a queued or running deploy.

#### Scenario: Old images pruned
- **WHEN** an app has more than 3 successful releases and the setting is unchanged
- **THEN** only the 3 newest images of that app remain in `tero-podman`'s Podman store

#### Scenario: Shared image counted once
- **WHEN** an app's live release is a restart of the previous image
- **THEN** that image counts once toward the count

#### Scenario: Setting lowered
- **WHEN** the admin lowers the setting from 3 to 1
- **THEN** nothing is deployed or removed until the next deploy goes live or the agent starts, and then only the live image of each app remains

#### Scenario: Setting out of range
- **WHEN** the setting is saved as 0 or 11
- **THEN** it is refused and unchanged

#### Scenario: Agent stopped mid-deploy
- **WHEN** the agent stops after a deploy goes live and before the old release is retired
- **THEN** on its next start the old container is removed and its image is kept

#### Scenario: Live image named wrongly in the database
- **WHEN** the live deploy's row is rewritten to name another image
- **THEN** pruning doesn't remove the image the running container uses

## MODIFIED Requirements

### Requirement: Live release keeps serving during a redeploy
When the app's "Run old and new releases together during deploys" setting is on, Tero SHALL start a redeploy's or rollback's container next to the live one, move the app's route to it only after it passes the start check, and only then stop and remove the old container. The old image SHALL be kept as image retention says.

#### Scenario: Failed redeploy
- **WHEN** a redeploy fails at any step
- **THEN** the app keeps answering from the release that was live before
