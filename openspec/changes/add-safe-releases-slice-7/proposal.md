## Why

Today a bad release can only be fixed by pushing a fix and waiting for a full build. Every redeploy deletes the previous release's image as soon as the new one is live, so there is nothing to go back to. Railway, Render and Vercel all offer a rollback to a recent release in one click, and an admin who self-hosts expects the same.

Rollback also touches the most sensitive part of Tero: an old release ran with old values, and getting those values back means `tero-keys` must keep them. The rules that protect variables in slice 6 have to hold for old values too.

Starting an app is also slow on small servers: `--userns=auto` makes rootless Podman copy every image layer with new owners before each start, about 6 minutes per deploy on a slow disk. Rollback is only useful if it is fast, so this slice fixes that too.

## What Changes

- **Proof that traffic moves only after the start check.** Slice 2 already starts the new release next to the old one and switches the proxy only once it answers. This slice adds the end-to-end proof: requests sent throughout a redeploy are all answered.
- **Deploy history with duration.** Each deploy shows its commit, message, trigger, state, start time and how long it took. A rollback says which deploy it went back to.
- **Kept images.** Retiring a release keeps its image. Tero keeps the images of the app's last 3 successful releases by default, the live one included (a server-wide setting from 1 to 10), and removes older ones after each deploy goes live and when the agent starts. A failed deploy's image is removed at once.
- **One-click rollback.** From the history, the admin picks an earlier successful deploy whose image is still kept. Tero queues a deploy with trigger `rollback` that starts that image, with no fetch and no build, through the same start check and switch as any deploy.
- **The values that deploy ran with.** `tero-keys` keeps a copy of the run values it released for each deploy, encrypted and tied to the app and the deploy, for as long as the image is kept. A rollback asks for that copy. The admin's saved variables don't change, so the app page shows them as pending changes until the next deploy.
- **A fresh check for rollback on an app with a sealed variable,** as for any variable change on such an app.
- **Rollback is refused while a deploy is queued or running,** and for a deploy built from another repository, branch or folder. Releases are matched by GitHub's repository id, so rollback keeps working after the repository is renamed or transferred on GitHub.
- **Faster starts.** Measure the copy on both tested releases, then replace `--userns=auto` with whatever removes it while every app still runs as host ids of its own.
- `sudo tero rotate-key` re-seals the kept values, `sudo tero assume-breach` deletes them along with the images, and `sudo tero backup` leaves them out.

## Capabilities

### New Capabilities

- `rollback`: rolling back to a kept release, with its values, and the rules that refuse one.

### Modified Capabilities

- `deployments`: history fields and duration, the `rollback` trigger, kept images and pruning, and the switch proven under load.
- `key-service`: per-deploy copies of released run values, their release for a rollback, pruning, rotation and the rollback confirmation.
- `process-isolation`: how each app gets host ids of its own without copying its image on every start.
- `breach-response`: `assume-breach` deletes the kept values.
- `security-log`: rollback and released-copy events.
- `backup-restore`: backups leave out kept values and deploy history.

## Impact

- `tero.db` (`0001_apps.sql`, edited in place): `rollback` trigger, `rollback_of` on `deploys`, and a server settings row with the retention count.
- `tero-keys` (`0001_keys.sql`, edited in place): a `release_copies` table, new verbs for the agent and dashboard, `key.rotate` and the breach path.
- Agent: retiring keeps images, a pruning pass, the rollback path in the pipeline, `removeLeftovers` keeping kept images, and the new user namespace setup in `containers.Start`.
- Dashboard API: `startedAt` on deploys, a rollback route, which deploys can be rolled back to and why not.
- Dashboard: the retention setting, history and rollback markup in English and Spanish, for Cele to design.
- e2e (on EC2 only): load during a redeploy, rollback with and without variables, pruning, start time.
- Docs: `docs/variables.md` (old values kept for rollback), `docs/breach.md`, `docs/backup.md`, `docs/security/asvs-l2.md`, `docs/security/sp800-190.md`, `openspec/roadmap.md`, `openspec/config.yaml`, and `openspec/drafts/deployments/spec.md` (moved into this change).
