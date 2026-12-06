Implements all of slice 7: the new capability `rollback` and this change's deltas to `deployments`, `key-service`, `process-isolation`, `breach-response`, `security-log` and `backup-restore`. Each task names the spec scenarios it makes pass, written as `capability: Scenario`. Each part is a vertical slice that ends with something an admin can do, proven end to end on throwaway EC2 instances through `scripts/ec2-test.sh` (never locally), on Ubuntu 24.04 and 26.04, amd64 and arm64. Go and web unit tests cover each part before its e2e run. TypeScript follows the code-style skill.

## 0. Settle the open decisions

- [x] 0.1 Lean answers the product decisions in `design.md` (answered 2026-11-26: retention configurable, default 3)
- [ ] 0.2 Cele designs the history row, the rollback action and confirmation, the retention setting, the "rolled back" notice and the reasons rollback isn't offered; the markup below is a placeholder until then

## 1. Prove the switch and show the full history

- [x] 1.1 e2e: send requests in a loop through the app's HTTPS address during a redeploy and count every answer. Covers `deployments: Requests during a deploy`. If any request fails, fix the switch before going on
  - [x] It failed on Ubuntu 24.04 (a TLS handshake dropped by Caddy's reload); the switch now swaps an in-memory upstream with no reload, retries refused connections and drains the old release for 5 seconds
  - [x] Green on all four EC2 servers
- [x] 1.2 Return `startedAt` from the deploys API and show the duration, counting up while running, in `deploy-list.tsx` (English and Spanish, markup only). Covers `deployments: View history`, `Deploy in progress`

## 2. Keep images and prune them

- [x] 2.1 Stop removing the old image in `retireOldRelease`; keep removing a failed deploy's image. Covers `deployments: Failed redeploy` (modified)
- [x] 2.2 One pruning function: kept set from the database (the setting's count of newest distinct successful images per app), plus the image of the running live container and of any queued or running deploy, everything else under `localhost/tero/<app>:deploy-*` removed. Call it after promote and from `removeLeftovers` in place of `removeLeftoverImages`. Unit tests for shared images and rewritten rows. Covers `deployments: Old images pruned`, `Shared image counted once`, `Setting lowered`, `Agent stopped mid-deploy`, `Live image named wrongly in the database`
- [x] 2.3 Server setting "Releases kept for rollback" (1 to 10, default 3) in `tero.db`, its API route and a field on the settings page (markup only); saving deploys and prunes nothing. Covers `deployments: Setting out of range`
- [x] 2.4 API: `canRollBack` and its reason per deploy (not successful, live, image pruned, deploy in progress), from `image_kept`, which the agent clears when it removes an image. No button yet. The reason for another repository id, branch or folder comes with 3.2, which records the source per image
- [x] 2.5 e2e for this part on EC2: `deployments: Old images pruned`, `Setting lowered`, `Setting out of range`. `Shared image counted once` and `Live image named wrongly in the database` are unit tests

## 3. Rollback for apps with no variables

- [x] 3.1 `0001_apps.sql`: `rollback` in `trigger_type`, `rollback_of` on `deploys`. `deploys.EnqueueRollback`, refused while a deploy is queued or running
- [x] 3.2 Record GitHub's repository id in every image's `tero.source` label, for apps without variables too
- [x] 3.3 Pipeline: a rollback skips fetch and build, copies the target's image, commit and message, re-checks the target (same app, successful, `IsAppImage`, image present, `tero.source` with the approved source's repository id, branch and folder) and runs the existing start, check, promote and retire path. Covers `rollback: Roll back to a previous release`, `Failed rollback`, `No build`, `Image swapped in the database`, `Built from another source`, `Repository renamed on GitHub`
  - [x] Until part 4, the dashboard and the agent refuse a rollback of an app with variables, and the agent also refuses one whose key service answer has values. A rollback leaves changes saved since pending
- [x] 3.4 `POST /api/apps/{name}/deploys/{id}/rollback`, the rollback action in the history and the "rolled back" notice on the app page (markup only). Covers `rollback: Deploy in progress`, `Image no longer kept`, `Push after a rollback`, `Rollback of an app with no variables`
  - [x] The dashboard can't read image labels, so it gives no "another source" reason: the dashboard can't change an app's repository, branch or folder, and only a rewritten database names such a release, which the agent refuses
- [x] 3.5 e2e for this part, with a rename through the fake GitHub on EC2. `Failed rollback` isn't in e2e: a kept release already passed its start check once, and a failing one takes the same path as a failed restart

## 4. Rollback with the values it ran with

- [x] 4.1 `0001_keys.sql`: `release_copies`, sealed with additional data naming the table, app, deploy and key version. The run release writes a copy, and a later run release for the same deploy reads it. Covers `key-service: Restart after a reboot`, `Copy moved to another deploy`
- [x] 4.2 `from_deploy` on `variables.release`, with the source check by repository id, branch and folder and the agent-only rule; `copies.keep` after every prune (the agent lists the deploys whose image is kept, `tero-keys` drops the rest); the 12-per-app cap. Covers `key-service: Copy after a rename`, `Copy for another source`, `Dashboard asks for a copy`, `Pruned image`
- [x] 4.3 Rollback approval on a confirmed session for apps with a sealed variable, valid 5 minutes, required by `from_deploy`; the dashboard asks for the check. Covers `rollback: Rollback without a fresh check`, `Rollback queued by writing the database`
- [x] 4.4 Pending changes after a rollback: compare saved values with the live release's copy by name inside `tero-keys` and list differing names (never values). Covers `rollback: Rollback after a variable change`, `Redeploy after a rollback`
- [x] 4.5 `key.rotate` re-seals copies; `assume-breach` deletes them and says so; `backup` leaves them and history out; the events. Covers `key-service: Rotation re-seals copies`, `breach-response: Copies deleted`, `backup-restore: No rollback after restore`, `security-log: Rollback recorded`
- [x] 4.6 e2e for this part on EC2 (run 20261206-202057-32375, green on all four)

## 5. Starts that don't copy the image

Independent of parts 1 to 4; can run beside them.

- [ ] 5.1 Measure on EC2 (both releases, amd64 and arm64, a small burstable instance on gp3): first start, restart and a second image, with `--userns=auto`, a fixed `--uidmap` per app and fuse-overlayfs. Record the numbers and the app count each option allows in `design.md`, and bring them to Lean before 5.2
- [ ] 5.2 Build the option Lean picks: per-app id ranges recorded at app creation and re-checked by the agent against the subordinate range and BuildKit's slice, or fuse-overlayfs for `tero-podman` only. Lower `containers.Start`'s 10-minute timeout to match. Covers every `process-isolation: App container hardening` scenario
- [ ] 5.3 e2e for this part on EC2, with the Lynis score checked against the current minimum

## 6. Docs and wrap-up

- [ ] 6.1 `docs/variables.md` (old values kept for rollback, how long, and how to wipe them), `docs/breach.md`, `docs/backup.md`
- [ ] 6.2 `docs/security/asvs-l2.md` and `docs/security/sp800-190.md` for retention and the user namespace change
- [ ] 6.3 `openspec/roadmap.md` (tick slice 7, link this change, update the open decision on kept images), `openspec/config.yaml` context, and remove `openspec/drafts/deployments/spec.md`, now fully covered
- [ ] 6.4 Full e2e suite on EC2 on all four platforms
