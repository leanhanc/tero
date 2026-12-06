// Package deploys is the deploy queue shared by the service and the agent
// through the SQLite store. Both queue deploys; the agent claims them one at
// a time across the server and moves them through their states. An app has
// at most one deploy running and one queued: a newer trigger updates the
// queued one, which builds the branch head whenever it starts.
package deploys

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// State is where a deploy is in its life.
type State string

const (
	Queued     State = "queued"
	Building   State = "building"
	Starting   State = "starting"
	Live       State = "live"
	Failed     State = "failed"
	Superseded State = "superseded"
)

// interruptedReason is shown on deploys the agent finds half done when it
// starts, after a crash, a restart or a reboot.
const interruptedReason = "Tero restarted while this deploy was running. Redeploy to try again"

// Deploy is the part of a deploy row the agent needs to run it.
type Deploy struct {
	ID    int64
	AppID int64
	State State
	// NeedsBuild is false for a deploy that restarts the live image with new
	// values. It only changes how much work a deploy does.
	NeedsBuild bool
	// RollbackOf is the deploy whose image a rollback starts, or 0.
	RollbackOf int64
}

// TriggerType is what queued a deploy.
type TriggerType string

const (
	TriggerCreate TriggerType = "create"
	TriggerManual TriggerType = "manual"
	TriggerPush   TriggerType = "push"
	TriggerPoll   TriggerType = "poll"
	// TriggerVariables applies saved changes when the admin redeploys them.
	TriggerVariables TriggerType = "variables"
	// TriggerRollback starts an earlier release's kept image.
	TriggerRollback TriggerType = "rollback"
)

// Trigger is what queued a deploy. PushedBy and RequestedSHA are set for a
// push, and only shown: the agent builds the branch head when it starts.
type Trigger struct {
	Type         TriggerType
	PushedBy     string
	RequestedSHA string
	// SkipsBuild restarts the live image instead of building.
	SkipsBuild bool
}

// Enqueue queues a deploy of the app's tracked branch and returns its id.
// When the app already has a deploy queued, that one takes the newer
// trigger instead, and its id is returned. A queued deploy that needs a build
// keeps needing one and keeps its trigger when a trigger that skips the build
// arrives, so applying saved changes can't cancel a queued push. A queued
// rollback becomes a deploy of the branch.
func Enqueue(ctx context.Context, db *sql.DB, appID int64, trigger Trigger, now time.Time) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var queuedID int64
	var queuedNeedsBuild bool
	err = tx.QueryRowContext(ctx, "SELECT id, needs_build FROM deploys WHERE app_id = ? AND state = 'queued'", appID).Scan(&queuedID, &queuedNeedsBuild)
	isAlreadyQueued := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}

	if isAlreadyQueued && queuedNeedsBuild && trigger.SkipsBuild {
		return queuedID, tx.Commit()
	}
	if isAlreadyQueued {
		_, err = tx.ExecContext(ctx,
			"UPDATE deploys SET trigger_type = ?, pushed_by = ?, requested_sha = ?, needs_build = ?, rollback_of = 0 WHERE id = ?",
			string(trigger.Type), trigger.PushedBy, trigger.RequestedSHA, !trigger.SkipsBuild, queuedID)
		if err != nil {
			return 0, fmt.Errorf("update the queued deploy: %w", err)
		}
		return queuedID, tx.Commit()
	}

	result, err := tx.ExecContext(ctx,
		"INSERT INTO deploys (app_id, trigger_type, pushed_by, requested_sha, needs_build, queued_at) VALUES (?, ?, ?, ?, ?, ?)",
		appID, string(trigger.Type), trigger.PushedBy, trigger.RequestedSHA, !trigger.SkipsBuild, now.Unix())
	if err != nil {
		return 0, fmt.Errorf("queue the deploy: %w", err)
	}
	deployID, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}

	return deployID, tx.Commit()
}

// ErrDeployInProgress means the app has a deploy queued, building or starting.
var ErrDeployInProgress = errors.New("A deploy is in progress. Wait for it to finish, then roll back")

// ErrCannotRollBack means the deploy isn't an earlier release of the app whose
// image is still kept.
var ErrCannotRollBack = errors.New("This deploy can't be rolled back to: only an earlier release whose image is still kept can")

// EnqueueRollback queues a deploy that starts the image of the app's earlier
// release targetID, and returns its id. It is refused while the app has a deploy
// in progress: a rollback is chosen from the history, and replacing a queued
// push would surprise the admin. The agent checks the target again.
func EnqueueRollback(ctx context.Context, db *sql.DB, appID, targetID int64, now time.Time) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var hasDeployInProgress bool
	err = tx.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM deploys WHERE app_id = ? AND state IN ('queued', 'building', 'starting'))", appID).
		Scan(&hasDeployInProgress)
	if err != nil {
		return 0, err
	}
	if hasDeployInProgress {
		return 0, ErrDeployInProgress
	}

	var isKeptRelease bool
	err = tx.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM deploys WHERE id = ? AND app_id = ? AND state = 'superseded' AND image != '' AND image_kept = 1)",
		targetID, appID).Scan(&isKeptRelease)
	if err != nil {
		return 0, err
	}
	if !isKeptRelease {
		return 0, ErrCannotRollBack
	}

	result, err := tx.ExecContext(ctx,
		"INSERT INTO deploys (app_id, trigger_type, needs_build, rollback_of, queued_at) VALUES (?, ?, 0, ?, ?)",
		appID, string(TriggerRollback), targetID, now.Unix())
	if err != nil {
		return 0, fmt.Errorf("queue the rollback: %w", err)
	}
	deployID, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}

	return deployID, tx.Commit()
}

// ClaimNext moves the oldest queued deploy to building and returns it. It
// returns false when nothing is queued or another deploy is still running,
// since builds run one at a time on the server.
func ClaimNext(ctx context.Context, db *sql.DB, now time.Time) (Deploy, bool, error) {
	// The agent asks every second. Checking outside a transaction first means
	// an empty queue doesn't take the database's write lock each time.
	var hasQueued bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM deploys WHERE state = 'queued')").Scan(&hasQueued)
	if err != nil || !hasQueued {
		return Deploy{}, false, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Deploy{}, false, err
	}
	defer tx.Rollback()

	var runningCount int
	err = tx.QueryRowContext(ctx, "SELECT count(*) FROM deploys WHERE state IN ('building', 'starting')").Scan(&runningCount)
	if err != nil {
		return Deploy{}, false, err
	}
	if runningCount > 0 {
		return Deploy{}, false, nil
	}

	deploy := Deploy{State: Building}
	err = tx.QueryRowContext(ctx, "SELECT id, app_id, needs_build, rollback_of FROM deploys WHERE state = 'queued' ORDER BY id LIMIT 1").
		Scan(&deploy.ID, &deploy.AppID, &deploy.NeedsBuild, &deploy.RollbackOf)
	if errors.Is(err, sql.ErrNoRows) {
		return Deploy{}, false, nil
	}
	if err != nil {
		return Deploy{}, false, err
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE deploys SET state = 'building', started_at = ?,
			pending_through = (SELECT coalesce(max(id), 0) FROM app_pending_changes WHERE app_id = ?)
		WHERE id = ?`, now.Unix(), deploy.AppID, deploy.ID)
	if err != nil {
		return Deploy{}, false, err
	}

	return deploy, true, tx.Commit()
}

// MarkStarting records that the deploy's image is built and its container is
// being started.
func MarkStarting(ctx context.Context, db *sql.DB, deployID int64) error {
	_, err := db.ExecContext(ctx, "UPDATE deploys SET state = 'starting' WHERE id = ? AND state = 'building'", deployID)
	return err
}

// Fail marks a deploy failed at step with a reason the admin can act on.
func Fail(ctx context.Context, db *sql.DB, deployID int64, step State, reason string, now time.Time) error {
	_, err := db.ExecContext(ctx,
		"UPDATE deploys SET state = 'failed', failed_step = ?, reason = ?, finished_at = ? WHERE id = ?",
		string(step), reason, now.Unix(), deployID)
	return err
}

// FailIfRunning fails a deploy that is still building or starting, at the
// step it was on. It leaves a deploy the pipeline already finished alone.
func FailIfRunning(ctx context.Context, db *sql.DB, deployID int64, reason string, now time.Time) error {
	_, err := db.ExecContext(ctx,
		"UPDATE deploys SET failed_step = state, state = 'failed', reason = ?, finished_at = ? WHERE id = ? AND state IN ('building', 'starting')",
		reason, now.Unix(), deployID)
	return err
}

// MarkInterrupted fails every deploy left building or starting, and returns
// how many there were. The agent calls it before claiming anything, so it
// only ever finds deploys a previous agent process was running.
func MarkInterrupted(ctx context.Context, db *sql.DB, now time.Time) (int64, error) {
	result, err := db.ExecContext(ctx,
		"UPDATE deploys SET failed_step = state, state = 'failed', reason = ?, finished_at = ? WHERE state IN ('building', 'starting')",
		interruptedReason, now.Unix())
	if err != nil {
		return 0, err
	}

	return result.RowsAffected()
}

// breachReason is why `tero assume-breach` failed an app's live release.
const breachReason = "Stopped by `tero assume-breach`, which deleted its image. Redeploy to build it again from source"

// FailLiveReleases fails every live release and marks every image removed,
// since `tero assume-breach` deletes them all: the agent doesn't try to start
// one again, and the dashboard tells the admin to redeploy and offers no
// rollback. It returns how many live releases there were.
func FailLiveReleases(ctx context.Context, db *sql.DB, now time.Time) (int64, error) {
	result, err := db.ExecContext(ctx,
		"UPDATE deploys SET state = 'failed', reason = ?, finished_at = ? WHERE state = 'live'",
		breachReason, now.Unix())
	if err != nil {
		return 0, err
	}
	if _, err := db.ExecContext(ctx, "UPDATE deploys SET image_kept = 0"); err != nil {
		return 0, err
	}

	return result.RowsAffected()
}

// RecordCommit stores the commit a deploy builds.
func RecordCommit(ctx context.Context, db *sql.DB, deployID int64, sha, message string) error {
	_, err := db.ExecContext(ctx, "UPDATE deploys SET commit_sha = ?, commit_message = ? WHERE id = ?", sha, message, deployID)
	return err
}

// RecordImage stores the image a deploy built.
func RecordImage(ctx context.Context, db *sql.DB, deployID int64, image string) error {
	_, err := db.ExecContext(ctx, "UPDATE deploys SET image = ?, image_kept = 1 WHERE id = ?", image, deployID)
	return err
}

// RecordContainer stores a deploy's container and the loopback port its
// PORT is published on.
func RecordContainer(ctx context.Context, db *sql.DB, deployID int64, container string, hostPort int) error {
	_, err := db.ExecContext(ctx, "UPDATE deploys SET container = ?, host_port = ? WHERE id = ?", container, hostPort, deployID)
	return err
}

// Release is a deploy that has, or had, a running container.
type Release struct {
	DeployID  int64
	AppID     int64
	AppName   string
	Image     string
	Container string
	HostPort  int
	// HasVariables says the agent must ask the key service for values before
	// starting this release's container.
	HasVariables bool
}

// LiveRelease returns the app's live release, if it has one.
func LiveRelease(ctx context.Context, db *sql.DB, appID int64) (Release, bool, error) {
	releases, err := queryReleases(ctx, db, "AND deploys.app_id = ?", appID)
	if err != nil || len(releases) == 0 {
		return Release{}, false, err
	}

	return releases[0], true, nil
}

// LiveReleases returns every app's live release.
func LiveReleases(ctx context.Context, db *sql.DB) ([]Release, error) {
	return queryReleases(ctx, db, "")
}

// SettledLiveReleases returns the live releases of apps with no deploy
// starting. While a deploy starts, it may have stopped the live container
// on purpose.
func SettledLiveReleases(ctx context.Context, db *sql.DB) ([]Release, error) {
	return queryReleases(ctx, db,
		"AND NOT EXISTS (SELECT 1 FROM deploys AS starting WHERE starting.app_id = deploys.app_id AND starting.state = 'starting')")
}

// IsSettledLive reports whether the deploy is still live with no deploy of
// its app starting.
func IsSettledLive(ctx context.Context, db *sql.DB, deployID int64) (bool, error) {
	var isSettled bool
	err := db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM deploys
			WHERE id = ? AND state = 'live'
				AND NOT EXISTS (SELECT 1 FROM deploys AS starting WHERE starting.app_id = deploys.app_id AND starting.state = 'starting')
		)`, deployID).Scan(&isSettled)
	return isSettled, err
}

// Promote makes the deploy live and the app's previous live deploy
// superseded, in one transaction so the app never has two or none. A rollback
// runs an earlier release, so it leaves the changes saved since then pending.
func Promote(ctx context.Context, db *sql.DB, deployID int64, now time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx,
		"UPDATE deploys SET state = 'superseded' WHERE state = 'live' AND app_id = (SELECT app_id FROM deploys WHERE id = ?)", deployID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE deploys SET state = 'live', finished_at = ? WHERE id = ?", now.Unix(), deployID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		DELETE FROM app_pending_changes
		WHERE app_id = (SELECT app_id FROM deploys WHERE id = ?)
			AND id <= (SELECT pending_through FROM deploys WHERE id = ?)
			AND (touches_build = 0 OR (SELECT needs_build FROM deploys WHERE id = ?) = 1)
			AND (SELECT rollback_of FROM deploys WHERE id = ?) = 0`, deployID, deployID, deployID, deployID)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// MarkBuilt records that a deploy built, though it was queued to restart: the
// app had no live release, or its live image came from another source. Its
// changes that reach a build are then applied too.
func MarkBuilt(ctx context.Context, db *sql.DB, deployID int64) error {
	_, err := db.ExecContext(ctx, "UPDATE deploys SET needs_build = 1 WHERE id = ?", deployID)
	return err
}

// ReuseRelease makes a deploy that needs no build run the given release's
// image and commit.
func ReuseRelease(ctx context.Context, db *sql.DB, deployID, releaseID int64) error {
	_, err := db.ExecContext(ctx, `
		UPDATE deploys SET (image, image_kept, commit_sha, commit_message) =
			(SELECT image, image_kept, commit_sha, commit_message FROM deploys WHERE id = ?)
		WHERE id = ?`, releaseID, deployID)
	return err
}

// RollbackTarget is the row a rollback names, as stored. The agent checks every
// field: the dashboard can write it.
type RollbackTarget struct {
	AppID         int64
	State         State
	Image         string
	IsImageKept   bool
	CommitSHA     string
	CommitMessage string
}

// LoadRollbackTarget returns the deploy a rollback starts the image of.
func LoadRollbackTarget(ctx context.Context, db *sql.DB, deployID int64) (RollbackTarget, bool, error) {
	var target RollbackTarget
	err := db.QueryRowContext(ctx,
		"SELECT app_id, state, image, image_kept, commit_sha, commit_message FROM deploys WHERE id = ?", deployID).
		Scan(&target.AppID, &target.State, &target.Image, &target.IsImageKept, &target.CommitSHA, &target.CommitMessage)
	if errors.Is(err, sql.ErrNoRows) {
		return RollbackTarget{}, false, nil
	}

	return target, err == nil, err
}

// PendingChange is a variable saved with another value than the live release
// runs with.
type PendingChange struct {
	Name         string
	TouchesBuild bool
}

// AddPendingChanges lists changes as saved since the app's live deploy. A name
// already listed stays as it is.
func AddPendingChanges(ctx context.Context, db *sql.DB, appID int64, changes []PendingChange) error {
	for _, change := range changes {
		_, err := db.ExecContext(ctx, `
			INSERT INTO app_pending_changes (app_id, name, touches_build)
			SELECT ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM app_pending_changes WHERE app_id = ? AND name = ?)`,
			appID, change.Name, change.TouchesBuild, appID, change.Name)
		if err != nil {
			return err
		}
	}

	return nil
}

// RecordStartProblem records why the agent can't start an app's live release,
// or clears it with an empty reason.
func RecordStartProblem(ctx context.Context, db *sql.DB, appID int64, reason string) error {
	_, err := db.ExecContext(ctx, "UPDATE apps SET start_problem = ? WHERE id = ? AND start_problem != ?", reason, appID, reason)
	return err
}

func queryReleases(ctx context.Context, db *sql.DB, filter string, args ...any) ([]Release, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT deploys.id, deploys.app_id, apps.name, deploys.image, deploys.container, deploys.host_port, apps.has_variables
		FROM deploys JOIN apps ON apps.id = deploys.app_id
		WHERE deploys.state = 'live' `+filter+` ORDER BY apps.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var releases []Release
	for rows.Next() {
		var release Release
		err := rows.Scan(&release.DeployID, &release.AppID, &release.AppName, &release.Image, &release.Container, &release.HostPort, &release.HasVariables)
		if err != nil {
			return nil, err
		}
		releases = append(releases, release)
	}

	return releases, rows.Err()
}

// WaitUntilServed waits until the service's proxy sends the app's traffic to
// hostPort, and reports whether it did before the timeout.
func WaitUntilServed(ctx context.Context, db *sql.DB, appName string, hostPort int, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		var count int
		err := db.QueryRowContext(ctx,
			"SELECT count(*) FROM served_routes WHERE app_name = ? AND host_port = ?", appName, hostPort).Scan(&count)
		if err != nil {
			return false, err
		}
		if count > 0 {
			return true, nil
		}

		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
