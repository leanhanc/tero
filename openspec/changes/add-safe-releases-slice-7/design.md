## Context

Each deploy runs in a container `tero-app-<name>-<deploy>` from an image `localhost/tero/<name>:deploy-<id>` that carries a `tero.source` label with the source it was built from. With "Run old and new releases together" on (the default), the agent starts the new container next to the live one, waits for any HTTP answer on `PORT`, promotes the deploy, waits until the service's proxy lists the new port in `served_routes`, then removes the old container and its image. A restart deploy (slice 6) shares its image with the live release, and retiring keeps a shared image.

At agent start, `removeLeftovers` removes every app container and app image that no live release uses. `deploys` already records commit, message, trigger, state, `queued_at`, `started_at` and `finished_at`; the API returns all but `started_at`.

`tero-keys` holds each app's current variables (`app_variables`) and approved source (`app_sources`). The agent's `variables.release` returns the values for a phase, for the source recorded in the image's label, and takes a deploy id only for the security log. Nothing keeps an earlier value once a variable is replaced or deleted.

`tero.db` is writable by the dashboard (`tero`) and the agent (`tero-agent`). The agent re-checks every field it reads, and never runs or removes a container or image it didn't make for that app.

Measured in slice 2 and since: `--userns=auto` gives each container a new slice of `tero-podman`'s subordinate ids, so Podman copies the image's layers with new owners before every start. On a slow disk that copy takes about 6 minutes, and `containers.Start` allows 10.

## Goals / Non-Goals

**Goals:**
- A failed or bad release can be undone in the time of a restart, without a build.
- A rollback can't be used to get values the admin can't otherwise get: a compromised dashboard learns nothing new from it, and the agent gets old values only for the deploy they were released for and only for an image from the approved source.
- Old values live no longer than the image they belong to.
- Disk use is bounded per app.
- Every app keeps host ids of its own after the user namespace change.

**Non-Goals:**
- Rollback after `assume-breach` or `restore`: both leave no kept images.
- Rolling back variables on their own, or a variable history page.
- Per-app limits and other settings (roadmap "Open decisions"). Only the retention count becomes a setting here.
- Pruning deploy rows or build logs (log retention is a roadmap open decision).
- Visual design and wording, which stay markup only for Cele.

## Decisions

### Switching without a reload

- **A new release swaps an in-memory upstream, not Caddy's config.** The first EC2 run of the load test dropped 1 request in about 4,000 on Ubuntu 24.04 with a TLS handshake error, in the same second the service reloaded Caddy to point the app at its new port: a full reload drops connections caught mid-handshake. Each app's route now asks a `tero_app` dynamic upstream source for its live container on every request, and a `tero_app_live` matcher chooses between the proxy and the not-deployed page, both reading a map the service swaps atomically. Caddy reloads only when apps are added or removed, which changes the certificate subjects.
- **Retries and drain.** The proxy retries a connection the upstream refuses for up to 5 seconds against the current upstream, which is safe because nothing was sent. The agent waits 5 seconds after the proxy switches before removing the old container, so requests it already received can finish.

### History

- **Duration is `finished_at - started_at`,** shown for live, superseded and failed deploys. A queued deploy shows how long it has waited; a running one, how long it has run. The API adds `startedAt` and `rollbackOf`.
- **No new states.** A rolled-back-from release becomes `superseded` like any other. The rollback deploy shows "Rollback to <commit>" as its trigger.

### Kept images

- **Retire keeps the image.** `retireOldRelease` removes only the container. A failed deploy's image is still removed at once, since it can never be rolled back to.
- **Keep 3 per app by default, configurable.** Kept images are the distinct images of the app's newest successful deploys (live or superseded), the live one included. Restart and rollback deploys share their image, so they don't use up the count. Lean decided the count is a setting with a default of 3. It is one server-wide setting, "Releases kept for rollback", from 1 to 10, on the dashboard's settings page (where it shows is Cele's call). Changing it deploys nothing: images over a lower count go at the next prune, after a deploy or an agent start. A compromised dashboard could set it to 1, which at worst prunes old releases early, never the live one. 3 bounds disk at roughly 3 × the image size per app, which is 0.6 to 3 GB for a typical Railpack Node image.
- **Prune after promote and at agent start.** One function computes the kept set from the database, adds the live image and any image a queued or running deploy names, and removes every other `localhost/tero/<app>:deploy-*` image. It never removes an image it can't parse as an app image. The database can be rewritten by the dashboard, so a row can at worst keep an image or let one go early, never remove a live one: the live image comes from the running container, not only from the row.
- **The kept set is shown.** The API marks each deploy `canRollBack` with a reason when it can't: not successful, image pruned, the live release, or a deploy in progress. The dashboard can't read image labels, and can't change an app's repository, branch or folder, so a release from another source only comes from a rewritten database, which the agent refuses.

### Rollback

- **A rollback is a deploy.** `POST /api/apps/{name}/deploys/{id}/rollback` queues a deploy with trigger `rollback`, `needs_build = 0` and `rollback_of = id`. The pipeline skips fetch and build, copies the target's image, commit and message (as `ReuseRelease` does for restarts), and runs the same start, check, promote and retire path. The app's "Run old and new releases together" setting applies.
- **Refused while a deploy is queued or running,** as Redeploy is (decided by Lean). A rollback is something the admin chooses while looking at the history, so replacing a queued push without asking would surprise them.
- **The agent re-checks the target:** same app, successful, image present locally and named for this app (`IsAppImage`), `tero.source` label equal to the app's approved source. Never pulled. A target that fails any check fails the deploy with a reason the admin can act on.
- **Releases are matched by GitHub's repository id, branch and folder, not by name** (decided by Lean). The dashboard can't change an app's repository, branch or folder; the source changes only when the repository is renamed or transferred on GitHub, which keeps its id, and the admin approves the new name. History survives that: once the new name is approved, earlier releases of the same repository id, branch and folder can still be rolled back to. Every image's `tero.source` label records the repository id, for apps without variables too, so the agent and `tero-keys` can compare by id. A release whose label has another id, branch or folder (which only a rewritten database can produce) is never rolled back to. If a later slice lets the admin point an app at another repository, branch or folder, that change resets the app's history.
- **Deploy on push stays as it is** (decided by Lean). After a rollback, the next push deploys over it, as on Railway. The app page says the app is rolled back and that the next push replaces it.

### The values a rollback runs with

- **`tero-keys` keeps a copy of what it released.** Each `variables.release` for the run phase also writes `release_copies (app, deploy_id, source, key_version, values, released_at)`: the exact set of runtime and both-scoped values it just returned, sealed under the master key with additional data naming the table, the app, the deploy id and the key version. `tero-keys` makes the copy itself from what it holds, so the agent can't add or change a value in it. A later release for the same deploy (the reconciler restarting after a reboot) reads the copy instead of the current values, so a running release always gets the values it went live with. Lean decided a reboot restarts a live release with the values it went live with, not values saved since, since that is what the dashboard says is live.
- **A rollback asks for the target's copy.** `variables.release` gains `from_deploy`. `tero-keys` returns that copy only to the agent, only when the copy's source, the image source the agent sends and the approved source have the same repository id, branch and folder (the repository's name may differ after a rename), and records a security event naming both deploys. The rollback deploy's own copy is the target's values, so a later restart of it gets them too.
- **Saved variables don't change.** The admin's current variables stay as saved, and the app page lists the names whose values differ from the live release as pending changes, with the existing redeploy button. A rotated secret therefore stays rotated for the next deploy. Decided: Railway instead restores the variables as saved, but writing old sealed values back would undo a rotation without the admin seeing it.
- **Old values are kept as long as the image.** After each prune the agent tells `tero-keys` which of an app's deploys can still run, those whose image is kept plus deploys in progress (`copies.keep`), and `tero-keys` drops every other copy of that app. Listing what stays rather than what goes means a prune the key service missed is caught up at the next one. `tero-keys` also keeps at most 12 copies (the setting's maximum of 10, plus 2) per app on its own, newest deploy first, so an agent that never prunes can't grow it without bound. Deleting a variable leaves it in the copies of kept releases until they're pruned. Decided: deleting or replacing a sealed variable leaves the copies alone, so a rollback runs the release as it was; `docs/variables.md` says so, and `assume-breach` is the way to wipe them.
- **A fresh check on apps with a sealed variable.** Rolling back changes the values a running app sees, which slice 6 treats as a variable change. The dashboard asks for a confirmed session, and `tero-keys` records a rollback approval for (app, target deploy) valid 5 minutes, which `from_deploy` requires. Apps without sealed variables need only a live session.
- **Rotation, breach and backup.** `key.rotate` re-seals every copy. `assume-breach` deletes every copy (the images are already deleted) and its report says rollback is gone until new deploys go live. `backup` leaves copies and history out; a restored server starts with no rollback.

### Faster starts

- **Measure first.** On EC2 (both tested releases, amd64 and arm64, gp3 and a small burstable instance), time `podman run` for a 300 MB Railpack image with `--userns=auto`, with a fixed `--uidmap` per app, and with fuse-overlayfs, on first start, restart, and a second image of the same app.
- **Candidate: a fixed id range per app.** Each app gets a 65,536-id slice chosen from its id when it is created and recorded in the database, re-checked by the agent against the subordinate range and BuildKit's slice. Podman's storage can then reuse a layer already copied for that mapping, so restarts and rollbacks don't copy. A new image still copies its own new layers once. The range limits how many apps fit, which the measurement must state.
- **Candidate: fuse-overlayfs,** which maps owners at read time instead of copying, at some CPU cost per file access, and needs `/dev/fuse` for `tero-podman` on the host, not in the app containers.
- **Requirement either way:** two apps never share a host uid, no app shares one with BuildKit, and `process-isolation: Apps run as different host uids` still passes. **Open (Lean):** which option, decided on the measurement.

## Security considerations

- **A compromised dashboard** can already queue deploys. With rollback it can also choose which kept release runs, and on an app with a sealed variable only during a confirmed session. It can't read a copy, can't pair an image with another deploy's copy (`tero-keys` binds the copy to the deploy and checks the source), and can't keep a copy alive past the `tero-keys` cap.
- **A compromised agent** already receives every value; copies don't widen that. It could ask for an old copy without an approval only on apps with no sealed variable, which it could already read in their current form.
- **Old secrets live longer.** Until pruned, a replaced value is still on disk in `tero-keys`, encrypted. That is the price of rollback with old values and goes in the docs, with `assume-breach` as the full wipe. (ASVS 14.2.4-style retention.)
- **Disk exhaustion.** Kept images are bounded per app by the setting, at most 10.
- **Database rows are untrusted.** Every image and container the agent touches is re-derived and checked by name and label, as today.
- **User namespaces.** Any change keeps per-app host ids, the subordinate range checks, and no `/dev/fuse` inside app containers.

## Risks / Trade-offs

- **Reboot behaviour changes** for apps with pending changes, as Lean decided: they restart with the values they went live with, not the newly saved ones. That matches what the page shows but differs from slice 6.
- **The user namespace change may not have a clean win.** If neither candidate is fast enough without weakening isolation, the slice ships rollback with today's start time and the measurement goes back to the roadmap.
- **e2e CI isn't running yet** (it waits on Lean deploying `infra/e2e-ci.yaml`), so this slice's e2e runs through `scripts/ec2-test.sh` on throwaway instances until it is.
