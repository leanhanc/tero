package deploys

import (
	"context"
	"database/sql"
	"errors"
)

// The range and default of the "Releases kept for rollback" setting.
const (
	MinReleasesKept     = 1
	MaxReleasesKept     = 10
	DefaultReleasesKept = 3
)

// ErrReleasesKeptOutOfRange means the setting was outside its range.
var ErrReleasesKeptOutOfRange = errors.New("Keep from 1 to 10 releases")

// ReleasesKept returns how many of each app's newest successful releases keep
// their image. A value outside the range, which only a write that skips the
// dashboard can store, reads as the default.
func ReleasesKept(ctx context.Context, db *sql.DB) (int, error) {
	var count int
	err := db.QueryRowContext(ctx, "SELECT releases_kept FROM server_settings WHERE id = 1").Scan(&count)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultReleasesKept, nil
	}
	if err != nil {
		return 0, err
	}

	isInRange := count >= MinReleasesKept && count <= MaxReleasesKept
	if !isInRange {
		return DefaultReleasesKept, nil
	}

	return count, nil
}

// SetReleasesKept saves the setting. It deploys and removes nothing: images
// over a lower count go at the agent's next prune.
func SetReleasesKept(ctx context.Context, db *sql.DB, count int) error {
	isInRange := count >= MinReleasesKept && count <= MaxReleasesKept
	if !isInRange {
		return ErrReleasesKeptOutOfRange
	}

	_, err := db.ExecContext(ctx, "UPDATE server_settings SET releases_kept = ? WHERE id = 1", count)
	return err
}

// KeptImages returns the images to keep: for each app, the images of its
// newest successful releases, each image counted once however many deploys
// ran it, and the images of deploys queued or running.
func KeptImages(ctx context.Context, db *sql.DB, releasesKept int) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT image FROM (
			SELECT image, ROW_NUMBER() OVER (PARTITION BY app_id ORDER BY MAX(id) DESC) AS newness
			FROM deploys
			WHERE state IN ('live', 'superseded') AND image != ''
			GROUP BY app_id, image
		) WHERE newness <= ?
		UNION
		SELECT image FROM deploys WHERE state IN ('queued', 'building', 'starting') AND image != ''`, releasesKept)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	kept := map[string]bool{}
	for rows.Next() {
		var image string
		if err := rows.Scan(&image); err != nil {
			return nil, err
		}
		kept[image] = true
	}

	return kept, rows.Err()
}

// MarkImageRemoved records that an image is gone, on every deploy that ran it.
func MarkImageRemoved(ctx context.Context, db *sql.DB, image string) error {
	_, err := db.ExecContext(ctx, "UPDATE deploys SET image_kept = 0 WHERE image = ?", image)
	return err
}

// KeptReleases returns, for every app, the deploys whose values the key
// service keeps: releases whose image is kept, and deploys in progress.
func KeptReleases(ctx context.Context, db *sql.DB, kept map[string]bool) (map[string][]int64, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT apps.name, deploys.id, deploys.state, deploys.image
		FROM apps LEFT JOIN deploys ON deploys.app_id = apps.id
			AND deploys.state IN ('live', 'superseded', 'queued', 'building', 'starting')
		ORDER BY apps.name, deploys.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	releases := map[string][]int64{}
	for rows.Next() {
		var app string
		var deployID sql.NullInt64
		var state, image sql.NullString
		if err := rows.Scan(&app, &deployID, &state, &image); err != nil {
			return nil, err
		}
		if _, isListed := releases[app]; !isListed {
			releases[app] = []int64{}
		}

		isFinished := state.String == string(Live) || state.String == string(Superseded)
		isKept := deployID.Valid && (!isFinished || kept[image.String])
		if isKept {
			releases[app] = append(releases[app], deployID.Int64)
		}
	}

	return releases, rows.Err()
}
