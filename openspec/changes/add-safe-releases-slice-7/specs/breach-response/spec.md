## ADDED Requirements

### Requirement: Assume-breach removes kept values
`sudo tero assume-breach` SHALL delete every copy of released values in the key service, along with the app images, and its report SHALL say that rollback is unavailable until new deploys go live.

#### Scenario: Copies deleted
- **WHEN** the admin runs `sudo tero assume-breach` on a server with kept releases
- **THEN** the key service holds no copy, and no deploy offers rollback
