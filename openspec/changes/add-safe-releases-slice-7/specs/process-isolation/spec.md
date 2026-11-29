## MODIFIED Requirements

### Requirement: App container hardening
Every app container SHALL run with all capabilities dropped, `no-new-privileges`, a user namespace that maps it to a range of `tero-podman`'s subordinate ids no other app and not BuildKit uses, and a network namespace of its own with no route to the host's loopback, with its port published on `127.0.0.1` only. Starting a container from an image the app has already run SHALL NOT copy the image's layers.

#### Scenario: Container options
- **WHEN** an app's container is running
- **THEN** `podman inspect` shows no added capabilities, `no-new-privileges`, a user namespace of the app's own, a network mode of its own (pasta or slirp4netns), and its port bound only to `127.0.0.1`

#### Scenario: Apps run as different host uids
- **WHEN** two apps are running while a build runs
- **THEN** their processes have different host uids, both inside `tero-podman`'s subordinate range, and neither shares one with BuildKit

#### Scenario: Apps can't reach each other directly
- **WHEN** one app's container tries to connect to another app's published port through the host's loopback, the container gateway or the host's address
- **THEN** the connection fails

#### Scenario: App port not exposed
- **WHEN** an app is running
- **THEN** its published port refuses connections from outside the server, and the app is reachable only through its HTTPS address

#### Scenario: Restart doesn't copy the image
- **WHEN** an app's live release is restarted, or rolled back to a kept image it ran before
- **THEN** Podman doesn't copy the image's layers, measured by the start taking under 30 seconds on the smallest tested server
