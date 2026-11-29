## ADDED Requirements

### Requirement: Copies of released values
Each time the key service releases an app's values for a run, it SHALL keep a copy of exactly the values it returned, encrypted under the master key and tied to the app and the deploy. A later run release for the same deploy SHALL return that copy. A release for a rollback SHALL return the target deploy's copy, only to the agent, only when the copy's source, the image's source and the approved source have the same GitHub repository id, branch and folder, and on an app with a sealed variable only within 5 minutes of a rollback approval for that target.

#### Scenario: Restart after a reboot
- **WHEN** an app's live release went live with `GREETING=hello`, the admin saved `GREETING=bye` without redeploying, and the server reboots
- **THEN** the app starts with `hello`

#### Scenario: Copy moved to another deploy
- **WHEN** a copy's ciphertext is moved to another deploy's row
- **THEN** it doesn't open

#### Scenario: Copy after a rename
- **WHEN** the agent asks for a copy whose source names the repository's old name, with the same repository id, branch and folder as the approved source
- **THEN** the copy is released

#### Scenario: Copy for another source
- **WHEN** the agent asks for a copy with an image source whose repository id, branch or folder differs from the copy's
- **THEN** it is refused and `variables_release_refused` is recorded

#### Scenario: Dashboard asks for a copy
- **WHEN** a process running as `tero` asks for a copy
- **THEN** it is refused

### Requirement: Copies kept only with their image
The key service SHALL drop a deploy's copy when the agent reports its image pruned, and SHALL keep at most 12 copies per app, dropping the oldest deploys' first. `sudo tero rotate-key` SHALL re-seal every copy.

#### Scenario: Pruned image
- **WHEN** an app's image is pruned
- **THEN** its deploy's copy is gone from the key service

#### Scenario: Rotation re-seals copies
- **WHEN** the admin runs `sudo tero rotate-key` and then rolls back
- **THEN** the rollback gets the values it went live with
