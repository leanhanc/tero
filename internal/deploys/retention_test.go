package deploys

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"testing"
)

// insertDeploy adds a finished or running deploy that ran image.
func insertDeploy(t *testing.T, db *sql.DB, appID int64, state State, image string) {
	t.Helper()

	_, err := db.Exec("INSERT INTO deploys (app_id, state, image, image_kept, queued_at) VALUES (?, ?, ?, 1, 1)", appID, state, image)
	if err != nil {
		t.Fatal(err)
	}
}

func keptImages(t *testing.T, db *sql.DB, releasesKept int) []string {
	t.Helper()

	kept, err := KeptImages(context.Background(), db, releasesKept)
	if err != nil {
		t.Fatal(err)
	}

	return slices.Sorted(maps.Keys(kept))
}

// deployments: Old images pruned / Shared image counted once
func TestKeptImagesAreEachAppsNewestDistinctReleases(t *testing.T) {
	db := openTestDB(t, "api", "web")
	insertDeploy(t, db, 1, Superseded, "api:1")
	insertDeploy(t, db, 1, Superseded, "api:2")
	insertDeploy(t, db, 1, Failed, "api:3")
	insertDeploy(t, db, 1, Superseded, "api:4")
	// A restart runs the image of the deploy before it.
	insertDeploy(t, db, 1, Live, "api:4")
	insertDeploy(t, db, 2, Live, "web:1")

	if got, want := keptImages(t, db, 2), []string{"api:2", "api:4", "web:1"}; !slices.Equal(got, want) {
		t.Errorf("kept with 2 = %v, want %v", got, want)
	}
	if got, want := keptImages(t, db, 1), []string{"api:4", "web:1"}; !slices.Equal(got, want) {
		t.Errorf("kept with 1 = %v, want %v", got, want)
	}
}

func TestKeptImagesIncludeDeploysInProgress(t *testing.T) {
	db := openTestDB(t, "api")
	insertDeploy(t, db, 1, Superseded, "api:1")
	insertDeploy(t, db, 1, Live, "api:2")
	insertDeploy(t, db, 1, Starting, "api:3")

	if got, want := keptImages(t, db, 1), []string{"api:2", "api:3"}; !slices.Equal(got, want) {
		t.Errorf("kept = %v, want %v", got, want)
	}
}

// deployments: Setting out of range
func TestReleasesKeptSetting(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	if count, _ := ReleasesKept(ctx, db); count != DefaultReleasesKept {
		t.Errorf("default = %d, want %d", count, DefaultReleasesKept)
	}
	for _, outOfRange := range []int{0, 11} {
		if err := SetReleasesKept(ctx, db, outOfRange); err != ErrReleasesKeptOutOfRange {
			t.Errorf("SetReleasesKept(%d) = %v", outOfRange, err)
		}
	}
	if err := SetReleasesKept(ctx, db, 7); err != nil {
		t.Fatal(err)
	}
	if count, _ := ReleasesKept(ctx, db); count != 7 {
		t.Errorf("after saving 7 = %d", count)
	}
}

func TestMarkImageRemovedClearsEveryDeployThatRanIt(t *testing.T) {
	db := openTestDB(t, "api")
	insertDeploy(t, db, 1, Superseded, "api:1")
	insertDeploy(t, db, 1, Live, "api:1")
	insertDeploy(t, db, 1, Superseded, "api:2")

	if err := MarkImageRemoved(context.Background(), db, "api:1"); err != nil {
		t.Fatal(err)
	}
	var keptCount int
	if err := db.QueryRow("SELECT count(*) FROM deploys WHERE image_kept = 1").Scan(&keptCount); err != nil {
		t.Fatal(err)
	}
	if keptCount != 1 {
		t.Errorf("deploys still marked kept = %d, want 1", keptCount)
	}
}

// key-service: Pruned image
func TestKeptReleasesAreThoseWhoseImageIsKept(t *testing.T) {
	db := openTestDB(t, "api", "web")
	insertDeploy(t, db, 1, Superseded, "api:1")
	insertDeploy(t, db, 1, Superseded, "api:2")
	insertDeploy(t, db, 1, Failed, "api:3")
	insertDeploy(t, db, 1, Live, "api:4")
	insertDeploy(t, db, 1, Building, "")

	releases, err := KeptReleases(context.Background(), db, map[string]bool{"api:2": true, "api:4": true})
	if err != nil {
		t.Fatal(err)
	}

	if got, want := releases["api"], []int64{2, 4, 5}; !slices.Equal(got, want) {
		t.Errorf("api's kept releases = %v, want %v", got, want)
	}
	webReleases, isListed := releases["web"]
	if !isListed || len(webReleases) != 0 {
		t.Errorf("web's kept releases = %v, %v, want an empty list so its copies are dropped", webReleases, isListed)
	}
}
