// Package deployer is the agent's pipeline for one deploy: fetch the
// branch's latest commit, build it, start it next to the live release (or in
// its place, when the app's setting says so), check it answers, and make it
// live. A failed deploy always leaves the previous release serving.
package deployer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/leanhanc/tero/internal/apps"
	"github.com/leanhanc/tero/internal/build"
	"github.com/leanhanc/tero/internal/containers"
	"github.com/leanhanc/tero/internal/deploylog"
	"github.com/leanhanc/tero/internal/deploys"
	"github.com/leanhanc/tero/internal/github"
	"github.com/leanhanc/tero/internal/githubapp"
	"github.com/leanhanc/tero/internal/keys"
	"github.com/leanhanc/tero/internal/retention"
	"github.com/leanhanc/tero/internal/source"
	"github.com/leanhanc/tero/internal/variables"
)

const (
	startTimeout     = 60 * time.Second
	lastOutputLines  = 50
	resumeOldTimeout = 60 * time.Second
	// routeSwitchTimeout bounds the wait for the service to switch its proxy,
	// which it checks for every second.
	routeSwitchTimeout = 15 * time.Second
	// drainTime lets requests the old release had already received finish
	// once the proxy sends new ones to the new release.
	drainTime = 5 * time.Second
	// cleanupTimeout bounds discarding a failed release, resuming the old
	// one and removing a replaced one, so a stuck podman can't keep the
	// deploy from ending.
	cleanupTimeout    = 2 * time.Minute
	internalErrorNote = "Tero hit an internal error during this deploy. Redeploy to try again"
)

// WorkDir holds checkouts and image tarballs while a deploy builds, in the
// agent's home, out of the service's reach.
const WorkDir = "/var/lib/tero-agent/builds"

// Pipeline runs deploys for the agent.
type Pipeline struct {
	DB *sql.DB
	// LogDir holds build logs, WorkDir checkouts and image tarballs.
	LogDir  string
	WorkDir string
	// Tokens mints the token a repository the GitHub App covers is fetched
	// with. Without it, only public repositories outside the App deploy.
	Tokens RepositoryTokens
	// Variables gives the agent the values of apps that have them.
	Variables variables.Releaser
	// GitHub finds the repository id an app's values are pinned to.
	GitHub RepositoryIDs
	Now    func() time.Time
}

// RepositoryIDs looks up GitHub's id for a repository. token may be empty for
// a public one.
type RepositoryIDs interface {
	RepositoryID(ctx context.Context, owner, name, token string) (int64, error)
}

// RepositoryTokens mints a token that reads one covered repository. revoke
// must be called once the fetch ends.
type RepositoryTokens interface {
	RepositoryToken(ctx context.Context, repositoryID int64) (token source.Token, revoke func(), err error)
}

// app is an app as the pipeline needs it. Every field is checked again
// here: the database is written by the service, which the agent doesn't
// trust.
type app struct {
	ID            int64
	Name          string
	Repository    source.Repository
	Branch        string
	RootDirectory string
	RunTogether   bool
	// GitHubRepositoryID is set when the GitHub App covers the repository.
	GitHubRepositoryID int64
	// PinnedRepositoryID is GitHub's id for the repository the first deploy
	// fetched, or 0 before it.
	PinnedRepositoryID int64
	HasVariables       bool
	// Source is the row as stored, compared exactly with the approved source
	// before anything is fetched.
	Source keys.AppSource
}

// Run takes a claimed deploy to live or failed. Failures the admin can act
// on are recorded on the deploy and return nil; other errors are returned
// for the agent to record.
func (p Pipeline) Run(ctx context.Context, deploy deploys.Deploy) error {
	logFile, err := deploylog.Create(p.LogDir, deploy.ID)
	if err != nil {
		return err
	}
	defer logFile.Close()
	log := deploylog.NewMasker(logFile)
	defer log.Close()

	deployApp, err := p.loadApp(ctx, deploy.AppID)
	if err != nil {
		fmt.Fprintf(log, "\n%s\n", internalErrorNote)
		return err
	}
	repositoryID, err := p.repositoryID(ctx, deployApp)
	if err == nil {
		err = p.pinRepository(ctx, deployApp, repositoryID)
	}
	if err != nil {
		return p.recordFailure(ctx, deploy.ID, deploys.Building, err, log)
	}
	// Every image records the repository's id, which a rollback compares, so
	// a rename on GitHub keeps earlier releases.
	deployApp.Source.RepositoryID = repositoryID

	live, hasLive, err := deploys.LiveRelease(ctx, p.DB, deployApp.ID)
	if err != nil {
		return err
	}
	// The row is written where the dashboard can reach it: a container or
	// image the agent didn't make for this app is never stopped, run or removed.
	if hasLive && !containers.IsReleaseOf(deployApp.Name, live.DeployID, live.Container, live.Image) {
		fmt.Fprintf(log, "\n%s\n", internalErrorNote)
		return fmt.Errorf("app %s's live release names container %q and image %q, which the agent didn't make for it", deployApp.Name, live.Container, live.Image)
	}

	image, sharesImage, err := p.prepareImage(ctx, deploy, deployApp, live, hasLive, log)
	if err != nil {
		return p.recordFailure(ctx, deploy.ID, deploys.Building, err, log)
	}

	if err := deploys.MarkStarting(ctx, p.DB, deploy.ID); err != nil {
		return err
	}

	err = p.release(ctx, deploy, deployApp, image, sharesImage, live, hasLive, log)
	return p.recordFailure(ctx, deploy.ID, deploys.Starting, err, log)
}

// prepareImage returns the image the deploy starts, and whether another
// release shares it: a rollback starts an earlier release's kept image, a
// restart the live one, and anything else builds.
func (p Pipeline) prepareImage(ctx context.Context, deploy deploys.Deploy, deployApp app, live deploys.Release, hasLive bool, log *deploylog.Masker) (string, bool, error) {
	if deploy.RollbackOf != 0 {
		image, err := p.rollbackImage(ctx, deploy, deployApp, log)
		return image, true, err
	}

	isRestart, err := p.canRestart(ctx, deploy, deployApp, live, hasLive)
	if err != nil {
		return "", false, err
	}
	if isRestart {
		fmt.Fprintln(log, "==> Restarting the live image with the saved variables. Nothing to fetch or build")
		return live.Image, true, deploys.ReuseRelease(ctx, p.DB, deploy.ID, live.DeployID)
	}

	image, err := p.buildImage(ctx, deploy, deployApp, log)
	return image, false, err
}

// errNotKeptRelease means the rollback names a deploy that isn't an earlier
// release of this app with its image kept.
var errNotKeptRelease = build.Failure{Reason: "This rollback names a deploy that isn't an earlier release of this app with its image kept. Nothing was started"}

// errImageGone means the rollback's image was removed since it was queued.
var errImageGone = build.Failure{Reason: "The image of the release this rollback goes back to is no longer kept. Nothing was started"}

// errOtherSource means the rollback's image was built from another repository,
// branch or folder than the app's.
var errOtherSource = build.Failure{Reason: "The release this rollback goes back to was built from another repository, branch or folder than this app's. Nothing was started"}

// rollbackImage checks the release a rollback goes back to and makes the
// deploy run its image, commit and message. The row is written where the
// dashboard can reach it, so the image must be this app's, still in Podman's
// store, and built from the app's repository, branch and folder, the
// repository compared by GitHub's id, which survives a rename. Nothing is
// pulled or built.
func (p Pipeline) rollbackImage(ctx context.Context, deploy deploys.Deploy, deployApp app, log *deploylog.Masker) (string, error) {
	fmt.Fprintf(log, "==> Rolling back to deploy %d with the values it ran with. Nothing to fetch or build\n", deploy.RollbackOf)

	target, exists, err := deploys.LoadRollbackTarget(ctx, p.DB, deploy.RollbackOf)
	if err != nil {
		return "", err
	}
	isKeptRelease := exists && target.AppID == deployApp.ID && target.State == deploys.Superseded &&
		target.IsImageKept && containers.IsAppImage(deployApp.Name, target.Image)
	if !isKeptRelease {
		return "", errNotKeptRelease
	}

	isPresent, err := containers.ImageExists(ctx, target.Image)
	if err != nil {
		return "", err
	}
	if !isPresent {
		_ = deploys.MarkImageRemoved(ctx, p.DB, target.Image)
		return "", errImageGone
	}

	imageSource, err := containers.ImageSource(ctx, deployApp.Name, target.Image)
	if err != nil {
		return "", err
	}
	if !imageSource.IsSameRelease(deployApp.Source) {
		return "", errOtherSource
	}

	return target.Image, deploys.ReuseRelease(ctx, p.DB, deploy.ID, deploy.RollbackOf)
}

// canRestart reports whether the deploy can restart the live image rather than
// build. A deploy queued to restart builds when there is no live image, or when
// that image came from another source, such as before a rename was approved,
// since its values are only released for the approved source. Such a deploy
// then counts as a build.
func (p Pipeline) canRestart(ctx context.Context, deploy deploys.Deploy, deployApp app, live deploys.Release, hasLive bool) (bool, error) {
	if deploy.NeedsBuild {
		return false, nil
	}

	isSameSource := false
	if hasLive {
		imageSource, err := containers.ImageSource(ctx, deployApp.Name, live.Image)
		if err != nil {
			return false, err
		}
		isSameSource = imageSource == deployApp.Source
	}
	if isSameSource {
		return true, nil
	}

	return false, deploys.MarkBuilt(ctx, p.DB, deploy.ID)
}

// buildImage fetches the commit into a fresh checkout and builds it. The
// checkout is removed afterwards.
func (p Pipeline) buildImage(ctx context.Context, deploy deploys.Deploy, deployApp app, log *deploylog.Masker) (string, error) {
	// Asked first, so a source that isn't approved does no work at all.
	buildValues, err := p.releaseForBuild(ctx, deploy, deployApp, log)
	if err != nil {
		return "", err
	}

	checkoutDir := filepath.Join(p.WorkDir, "deploy-"+strconv.FormatInt(deploy.ID, 10))
	if err := os.RemoveAll(checkoutDir); err != nil {
		return "", err
	}
	defer os.RemoveAll(checkoutDir)

	fmt.Fprintf(log, "==> Fetching %s (%s)\n", deployApp.Repository.URL(), deployApp.Branch)
	commit, err := p.fetch(ctx, deployApp, checkoutDir)
	if err != nil {
		return "", asFailure(err)
	}
	if err := deploys.RecordCommit(ctx, p.DB, deploy.ID, commit.SHA, commit.Message); err != nil {
		return "", err
	}
	fmt.Fprintf(log, "Commit %s: %s\n", commit.SHA[:min(12, len(commit.SHA))], commit.Message)

	sourceDir, err := source.BuildDirectory(checkoutDir, deployApp.RootDirectory)
	if err != nil {
		return "", asFailure(err)
	}

	image, err := build.Build(ctx, build.Request{
		AppName:   deployApp.Name,
		DeployID:  deploy.ID,
		SourceDir: sourceDir,
		WorkDir:   p.WorkDir,
		Log:       log,
		Source:    deployApp.Source,
		Variables: buildValues.Map(),
	})
	if err != nil {
		return "", err
	}

	return image, deploys.RecordImage(ctx, p.DB, deploy.ID, image)
}

// releaseForBuild gets the values this deploy's build uses.
func (p Pipeline) releaseForBuild(ctx context.Context, deploy deploys.Deploy, deployApp app, log *deploylog.Masker) (variables.Released, error) {
	return p.releaseValues(deployApp, log, func(releaser variables.Releaser) (variables.Released, error) {
		return variables.ForBuild(ctx, releaser, deployApp.Name, deployApp.Source, deploy.ID)
	})
}

// releaseValues asks the key service for an app's values. It always asks,
// since has_variables is written where the dashboard can reach it: turning it
// off must not skip the source check. The flag only decides whether an app may
// go ahead without values while the key service can't answer.
func (p Pipeline) releaseValues(deployApp app, log *deploylog.Masker, ask func(variables.Releaser) (variables.Released, error)) (variables.Released, error) {
	if p.Variables == nil {
		if deployApp.HasVariables {
			return nil, errNoKeyService
		}
		return nil, nil
	}

	released, err := ask(p.Variables)
	if errors.Is(err, keys.ErrUnavailable) && !deployApp.HasVariables {
		return nil, nil
	}
	if err != nil {
		return nil, asVariablesFailure(err)
	}
	log.Add(released.Masked())

	return released, nil
}

// releaseForRun gets the values the container of image runs with: for a
// rollback, the ones its target release ran with.
func (p Pipeline) releaseForRun(ctx context.Context, deploy deploys.Deploy, deployApp app, image string, log *deploylog.Masker) (map[string]string, error) {
	released, err := p.releaseValues(deployApp, log, func(releaser variables.Releaser) (variables.Released, error) {
		if deploy.RollbackOf != 0 {
			return variables.ForRollback(ctx, releaser, deployApp.Name, deployApp.Source, image, deploy.ID, deploy.RollbackOf)
		}
		return variables.ForImage(ctx, releaser, deployApp.Name, image, deploy.ID)
	})
	if err != nil {
		return nil, err
	}

	return released.Map(), nil
}

// release starts the new container and makes it live once it answers. A
// restart or a rollback shares its image with another release, so that image
// stays when either container goes.
func (p Pipeline) release(ctx context.Context, deploy deploys.Deploy, deployApp app, image string, sharesImage bool, live deploys.Release, hasLive bool, log *deploylog.Masker) error {
	// Before the old release stops: a refusal must leave it serving.
	values, err := p.releaseForRun(ctx, deploy, deployApp, image, log)
	if err != nil {
		if !sharesImage {
			p.discardNewRelease(ctx, "", image, log)
		}
		return err
	}

	shouldStopOldFirst := hasLive && !deployApp.RunTogether
	if shouldStopOldFirst {
		fmt.Fprintln(log, "==> Stopping the live release first, as this app's settings ask")
		if err := containers.Stop(ctx, live.Container); err != nil {
			return err
		}
	}

	fmt.Fprintln(log, "==> Starting the app")
	container, hostPort, startErr := containers.Start(ctx, deployApp.Name, deploy.ID, image, values)
	if startErr == nil {
		startErr = deploys.RecordContainer(ctx, p.DB, deploy.ID, container, hostPort)
	}
	if startErr == nil {
		startErr = containers.WaitReady(ctx, container, hostPort, startTimeout)
	}

	if startErr != nil {
		discardedImage := image
		if sharesImage {
			discardedImage = ""
		}
		p.discardNewRelease(ctx, container, discardedImage, log)
		if shouldStopOldFirst {
			p.resumeOldRelease(ctx, live, log)
		}
		return startErr
	}

	if err := deploys.Promote(ctx, p.DB, deploy.ID, p.Now()); err != nil {
		return err
	}
	fmt.Fprintln(log, "==> Live")
	if deploy.RollbackOf != 0 {
		p.listRolledBackValues(ctx, deploy, deployApp, log)
	}

	if hasLive {
		p.retireOldRelease(ctx, deployApp.Name, hostPort, live, log)
	}
	p.pruneImages(ctx, log)

	return nil
}

// retireOldRelease removes the previous release's container once the proxy
// serves the new one, and keeps its image for rollback. The deploy is already
// live, so nothing here can fail it: problems go to the log, and a container
// left behind is removed when the agent next starts.
func (p Pipeline) retireOldRelease(ctx context.Context, appName string, hostPort int, live deploys.Release, log io.Writer) {
	isServed, err := deploys.WaitUntilServed(ctx, p.DB, appName, hostPort, routeSwitchTimeout)
	// The proxy may still send traffic to the old release, so a stopping
	// agent leaves it running.
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		fmt.Fprintf(log, "Couldn't check that the proxy switched to the new release: %v\n", err)
	} else if !isServed {
		fmt.Fprintln(log, "The proxy hadn't switched to the new release yet when the old one was stopped")
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(drainTime):
	}

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := containers.Remove(cleanupCtx, live.Container, ""); err != nil {
		fmt.Fprintf(log, "Couldn't remove the previous release: %v\n", err)
	}
}

// listRolledBackValues lists the variables saved with other values than the
// rollback runs with as pending, so the app's page tells what a redeploy would
// change. The rollback is already live, so a failure only goes to the log.
func (p Pipeline) listRolledBackValues(ctx context.Context, deploy deploys.Deploy, deployApp app, log io.Writer) {
	if p.Variables == nil {
		return
	}

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	changed, err := p.Variables.CopyDifferences(cleanupCtx, deployApp.Name, deploy.ID)
	if errors.Is(err, keys.ErrUnavailable) && !deployApp.HasVariables {
		return
	}
	if err == nil {
		changes := make([]deploys.PendingChange, 0, len(changed))
		for _, variable := range changed {
			changes = append(changes, deploys.PendingChange{Name: variable.Name, TouchesBuild: variable.TouchesBuild})
		}
		err = deploys.AddPendingChanges(cleanupCtx, p.DB, deployApp.ID, changes)
	}
	if err != nil {
		fmt.Fprintf(log, "Couldn't list the variables saved since that release: %v\n", err)
		return
	}
	if len(changed) > 0 {
		fmt.Fprintf(log, "%d saved variables differ from the ones this release runs with. Redeploy to use them\n", len(changed))
	}
}

// pruneImages removes the images of releases the setting no longer keeps. A
// failure goes to the log and is tried again after the next deploy and when
// the agent starts.
func (p Pipeline) pruneImages(ctx context.Context, log io.Writer) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := retention.Prune(cleanupCtx, p.DB, p.copyKeeper()); err != nil {
		fmt.Fprintf(log, "Couldn't remove the images of older releases: %v\n", err)
	}
}

// copyKeeper is the key service, or nil without one: a nil Releaser in a
// CopyKeeper isn't nil.
func (p Pipeline) copyKeeper() variables.CopyKeeper {
	if p.Variables == nil {
		return nil
	}

	return p.Variables
}

func (p Pipeline) discardNewRelease(ctx context.Context, container, image string, log io.Writer) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if container != "" {
		if output := containers.LastOutput(cleanupCtx, container, lastOutputLines); output != "" {
			fmt.Fprintf(log, "\n==> Your app's last output\n%s\n", output)
		}
	}

	if err := containers.Remove(cleanupCtx, container, image); err == nil && image != "" {
		_ = deploys.MarkImageRemoved(cleanupCtx, p.DB, image)
	}
}

func (p Pipeline) resumeOldRelease(ctx context.Context, live deploys.Release, log io.Writer) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	fmt.Fprintln(log, "==> Starting the previous release again")

	err := containers.Resume(cleanupCtx, live.Container)
	if err == nil {
		err = containers.WaitReady(cleanupCtx, live.Container, live.HostPort, resumeOldTimeout)
	}
	if err != nil {
		fmt.Fprintf(log, "The previous release didn't come back: %v\n", err)
	}
}

// recordFailure fails the deploy at step with a reason the admin can act
// on. Errors that aren't the admin's to fix are returned for the agent.
func (p Pipeline) recordFailure(ctx context.Context, deployID int64, step deploys.State, err error, log *deploylog.Masker) error {
	if err == nil {
		return nil
	}
	// The agent is stopping; the deploy is marked interrupted when it starts
	// again.
	if ctx.Err() != nil {
		return err
	}

	reason, isActionable := actionableReason(err)
	if !isActionable {
		fmt.Fprintf(log, "\n%s\n", internalErrorNote)
		return err
	}

	reason = log.Mask(reason)
	fmt.Fprintf(log, "\n%s\n", reason)
	return deploys.Fail(context.WithoutCancel(ctx), p.DB, deployID, step, reason, p.Now())
}

func actionableReason(err error) (string, bool) {
	var failure build.Failure
	if errors.As(err, &failure) {
		return failure.Reason, true
	}

	var exited containers.ExitedError
	if errors.As(err, &exited) {
		return exited.Error(), true
	}
	if errors.Is(err, containers.ErrStartTimedOut) {
		return containers.ErrStartTimedOut.Error(), true
	}
	if errors.Is(err, containers.ErrNeverAnswered) {
		return err.Error(), true
	}

	return "", false
}

// asFailure marks the source package's errors the admin can fix.
// fetch clones the branch head. A repository the GitHub App covers is read
// with a token for that repository alone, revoked as soon as the clone ends.
func (p Pipeline) fetch(ctx context.Context, deployApp app, checkoutDir string) (source.Commit, error) {
	if deployApp.GitHubRepositoryID == 0 {
		return source.Clone(ctx, deployApp.Repository, "", deployApp.Branch, checkoutDir)
	}
	if p.Tokens == nil {
		return source.Commit{}, githubapp.ErrNotInstalled
	}

	token, revoke, err := p.Tokens.RepositoryToken(ctx, deployApp.GitHubRepositoryID)
	if err != nil {
		return source.Commit{}, err
	}
	defer revoke()

	return source.Clone(ctx, deployApp.Repository, token, deployApp.Branch, checkoutDir)
}

// errRepositoryMismatch means the app's repository URL and the repository the
// GitHub App connected it with are two repositories.
var errRepositoryMismatch = build.Failure{Reason: "This app's repository address now leads to another repository than the one GitHub connected it with. Check the repository on GitHub, then create the app again"}

// errRepositoryReplaced means the app's repository address leads to another
// repository than the one its first deploy fetched.
var errRepositoryReplaced = build.Failure{Reason: "This app's repository address now leads to another repository than the one Tero first deployed, as happens when a repository is deleted or renamed and someone else takes its name. Nothing was deployed. Check the repository on GitHub, then create the app again"}

// pinRepository records GitHub's id for the app's repository on its first
// deploy and refuses any later deploy from a repository with another id.
func (p Pipeline) pinRepository(ctx context.Context, deployApp app, repositoryID int64) error {
	if deployApp.PinnedRepositoryID != 0 {
		if deployApp.PinnedRepositoryID != repositoryID {
			return errRepositoryReplaced
		}
		return nil
	}

	_, err := p.DB.ExecContext(ctx,
		"UPDATE apps SET pinned_repository_id = ? WHERE id = ? AND pinned_repository_id = 0", repositoryID, deployApp.ID)
	return err
}

// repositoryID looks up GitHub's id for the repository at the app's URL, which
// pinRepository compares with the one the first deploy fetched, and the key
// service with the one pinned when an app's source was approved: a repository
// that took over the name after a deletion or a rename has another id. A repository the GitHub App covers is looked up with a token for
// its own id alone, and must be the repository at the URL that is cloned.
func (p Pipeline) repositoryID(ctx context.Context, deployApp app) (int64, error) {
	if p.GitHub == nil {
		return 0, errors.New("the agent has no GitHub client to look the repository up")
	}
	if deployApp.GitHubRepositoryID == 0 {
		return p.lookUpRepositoryID(ctx, deployApp, "")
	}
	if p.Tokens == nil {
		return 0, asFailure(githubapp.ErrNotInstalled)
	}

	token, revoke, err := p.Tokens.RepositoryToken(ctx, deployApp.GitHubRepositoryID)
	if err != nil {
		return 0, asFailure(err)
	}
	defer revoke()

	repositoryID, err := p.lookUpRepositoryID(ctx, deployApp, string(token))
	if err != nil {
		return 0, err
	}
	if repositoryID != deployApp.GitHubRepositoryID {
		return 0, errRepositoryMismatch
	}

	return repositoryID, nil
}

func (p Pipeline) lookUpRepositoryID(ctx context.Context, deployApp app, token string) (int64, error) {
	repositoryID, err := p.GitHub.RepositoryID(ctx, deployApp.Repository.Owner, deployApp.Repository.Name, token)
	if errors.Is(err, github.ErrNotFound) {
		return 0, build.Failure{Reason: source.ErrRepositoryNotFound.Error()}
	}
	if err != nil {
		return 0, build.Failure{Reason: "Tero couldn't look the repository up on GitHub, which it does before every deploy. Try again in a few minutes: " + err.Error()}
	}

	return repositoryID, nil
}

// errNoKeyService means the app has variables and this agent can't ask for
// them.
var errNoKeyService = errors.New("the agent has no key service to ask for this app's variables")

// asVariablesFailure marks the key service's answers the admin can act on.
func asVariablesFailure(err error) error {
	switch {
	case errors.Is(err, keys.ErrSourceNotApproved):
		return build.Failure{Reason: "This app's source changed since its variables were saved. Approve the new source on the app's page to deploy with them"}
	case errors.Is(err, keys.ErrNoCopy):
		return build.Failure{Reason: "Tero no longer keeps the variables that release ran with, so it can't go back to it. Nothing was started. Deploy instead"}
	case errors.Is(err, keys.ErrRollbackNotApproved):
		return build.Failure{Reason: "Rolling back an app with sealed variables needs your approval on the app's page, and approvals last 5 minutes. Nothing was started. Roll back again from the app's page"}
	case errors.Is(err, keys.ErrKeyNotLoaded):
		return build.Failure{Reason: "Some of this app's variables were sealed with a master key that was lost. Set them again on the app's page"}
	case errors.Is(err, keys.ErrUnavailable):
		return build.Failure{Reason: "The key service isn't running, so this app's variables aren't available. Check `systemctl status tero-keys` on the server and redeploy"}
	default:
		return err
	}
}

func asFailure(err error) error {
	isActionable := errors.Is(err, source.ErrRepositoryNotFound) || errors.Is(err, source.ErrBranchNotFound) ||
		errors.Is(err, source.ErrFolderNotFound) || errors.Is(err, githubapp.ErrNotInstalled)
	if isActionable {
		return build.Failure{Reason: err.Error()}
	}

	return err
}

func (p Pipeline) loadApp(ctx context.Context, appID int64) (app, error) {
	var loaded app
	var repositoryURL string
	err := p.DB.QueryRowContext(ctx,
		"SELECT id, name, repository, branch, root_directory, run_together, github_repository_id, pinned_repository_id, has_variables FROM apps WHERE id = ?", appID).
		Scan(&loaded.ID, &loaded.Name, &repositoryURL, &loaded.Branch, &loaded.RootDirectory, &loaded.RunTogether, &loaded.GitHubRepositoryID, &loaded.PinnedRepositoryID, &loaded.HasVariables)
	if err != nil {
		return app{}, fmt.Errorf("load app %d: %w", appID, err)
	}

	if err := apps.CheckName(loaded.Name); err != nil {
		return app{}, fmt.Errorf("app %d has an invalid name %q", appID, loaded.Name)
	}
	repository, err := source.ParseRepository(repositoryURL)
	if err != nil {
		return app{}, fmt.Errorf("app %s has an invalid repository %q", loaded.Name, repositoryURL)
	}
	if err := source.CheckBranchName(loaded.Branch); err != nil {
		return app{}, fmt.Errorf("app %s has an invalid branch %q", loaded.Name, loaded.Branch)
	}
	loaded.Repository = repository
	loaded.Source = keys.AppSource{Repository: repositoryURL, Branch: loaded.Branch, RootDirectory: loaded.RootDirectory}

	return loaded, nil
}
