// Package retention keeps the images of each app's newest successful releases,
// for rollback, and removes the rest from tero-podman's store.
package retention

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/leanhanc/tero/internal/containers"
	"github.com/leanhanc/tero/internal/deploys"
	"github.com/leanhanc/tero/internal/keys"
	"github.com/leanhanc/tero/internal/podman"
	"github.com/leanhanc/tero/internal/variables"
)

// appImagePattern is how the agent names every image it builds. Nothing else
// in the store is ever removed here.
var appImagePattern = regexp.MustCompile(`^localhost/tero/[a-z][a-z0-9-]*:deploy-[0-9]+$`)

// Prune removes every app image the setting doesn't keep, and has the key
// service drop the values kept for those releases. The database can be written
// by the dashboard, so it can at worst keep an image or let one go early: an
// image any app container uses, running or stopped, is always kept, whatever
// the rows say. copies may be nil when the agent has no key service.
func Prune(ctx context.Context, db *sql.DB, copies variables.CopyKeeper) error {
	releasesKept, err := deploys.ReleasesKept(ctx, db)
	if err != nil {
		return err
	}
	kept, err := deploys.KeptImages(ctx, db, releasesKept)
	if err != nil {
		return err
	}
	inUse, err := imagesInUse(ctx)
	if err != nil {
		return err
	}
	stored, err := storedAppImages(ctx)
	if err != nil {
		return err
	}

	for _, image := range removable(stored, kept, inUse) {
		if _, err := podman.Run(ctx, "rmi", "--ignore", image); err != nil {
			return fmt.Errorf("remove image %s: %w", image, err)
		}
		if err := deploys.MarkImageRemoved(ctx, db, image); err != nil {
			return err
		}
	}

	return keepCopies(ctx, db, copies, kept)
}

// keepCopies has the key service keep values only for releases that can still
// run: kept images and deploys in progress. A key service that isn't running
// drops them at the next prune.
func keepCopies(ctx context.Context, db *sql.DB, copies variables.CopyKeeper, kept map[string]bool) error {
	if copies == nil {
		return nil
	}

	releases, err := deploys.KeptReleases(ctx, db, kept)
	if err != nil {
		return err
	}
	for app, deployIDs := range releases {
		err := copies.KeepCopies(ctx, app, deployIDs)
		if errors.Is(err, keys.ErrUnavailable) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("drop the values of %s's pruned releases: %w", app, err)
		}
	}

	return nil
}

// removable returns the stored app images that are neither kept nor in use.
func removable(stored []string, kept, inUse map[string]bool) []string {
	var images []string
	for _, image := range stored {
		isAppImage := appImagePattern.MatchString(image)
		if !isAppImage || kept[image] || inUse[image] {
			continue
		}
		images = append(images, image)
	}

	return images
}

// storedAppImages lists the app images in tero-podman's store.
func storedAppImages(ctx context.Context) ([]string, error) {
	output, err := podman.Run(ctx, "images", "--format", "{{.Repository}}:{{.Tag}}")
	if err != nil {
		return nil, err
	}

	return strings.Fields(output), nil
}

// imagesInUse returns the image of every app container, running or not.
func imagesInUse(ctx context.Context) (map[string]bool, error) {
	output, err := podman.Run(ctx, "ps", "--all", "--filter", "label="+containers.AppLabel, "--format", "{{.Image}}")
	if err != nil {
		return nil, err
	}

	inUse := map[string]bool{}
	for _, image := range strings.Fields(output) {
		inUse[image] = true
	}

	return inUse, nil
}
