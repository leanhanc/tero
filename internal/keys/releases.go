package keys

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The key service keeps a copy of the runtime values it released for each
// deploy's container. A later start of the same deploy, after a reboot, gets
// that copy, and a rollback gets its target's, so a release always runs with
// the values it went live with. A copy is made here from what this service
// released, never from what a caller sends, and lives as long as its image.

// ErrNoCopy means the key service holds no values for the release a rollback
// goes back to.
var ErrNoCopy = errors.New("the values that release ran with aren't kept")

// ErrRollbackNotApproved means a rollback of an app with a sealed variable
// wasn't approved on a confirmed session in the last few minutes.
var ErrRollbackNotApproved = errors.New("this rollback wasn't approved in the last few minutes")

const (
	// maxCopiesPerApp is the most releases kept for rollback (10) plus the
	// live one and one starting. The oldest go first, so an agent that never
	// prunes can't make the table grow.
	maxCopiesPerApp = 12
	// rollbackApprovalLifetime is how long after the admin's approval a
	// rollback of an app with a sealed variable gets its values.
	rollbackApprovalLifetime = 5 * time.Minute
)

// releaseCopy is a row of release_copies.
type releaseCopy struct {
	source    AppSource
	value     sealed
	hasSealed bool
}

func copyPurpose(app string, deployID int64) string {
	return "release_copies.value_set." + app + "." + strconv.FormatInt(deployID, 10)
}

// IsSameRelease reports whether two sources name the same repository, by
// GitHub's id, branch and folder. The repository's name may differ after a
// rename or a transfer.
func (source AppSource) IsSameRelease(other AppSource) bool {
	return source.RepositoryID > 0 && source.RepositoryID == other.RepositoryID &&
		source.Branch == other.Branch && source.RootDirectory == other.RootDirectory
}

// releaseRun returns the values for a deploy's container: the copy made when
// the deploy first started, or the current values, which are then copied.
func (s *Service) releaseRun(ctx context.Context, release ReleaseRequest) ([]ReleasedVariable, error) {
	stored, isCopied, err := s.loadOpenableCopy(ctx, release.App, release.DeployID)
	if err != nil {
		return nil, err
	}
	if isCopied {
		return s.releaseCopy(ctx, release, stored)
	}

	released, err := s.releaseCurrent(ctx, release)
	if err != nil || !release.Source.isValid() {
		return released, err
	}
	if err := s.storeCopy(ctx, release.App, release.DeployID, release.Source, released); err != nil {
		return nil, err
	}

	return released, nil
}

// releaseCopy returns a deploy's copy for an image of the repository, branch
// and folder it was made for. The copy was released for an approved source, so
// a later approval, or none after the last variable was deleted, doesn't change
// what the release runs with.
func (s *Service) releaseCopy(ctx context.Context, release ReleaseRequest, stored releaseCopy) ([]ReleasedVariable, error) {
	if !stored.source.IsSameRelease(release.Source) {
		return nil, s.refuse(ctx, release)
	}

	values, err := s.openCopy(release.App, release.DeployID, stored)
	if err != nil {
		return nil, err
	}
	if err := s.recordSealedReleases(ctx, release, values); err != nil {
		return nil, err
	}

	return values, nil
}

// releaseForRollback returns the values the rollback's target went live with,
// and copies them for the rollback. Source is the app's source as the agent
// just looked it up on GitHub, which must still be approved, and ImageSource
// is the target image's: both must be the copy's repository, branch and
// folder. On an app with a sealed variable, the admin must have approved this
// rollback on a confirmed session minutes before.
func (s *Service) releaseForRollback(ctx context.Context, release ReleaseRequest) ([]ReleasedVariable, error) {
	isValid := release.Phase == PhaseRun && release.FromDeploy > 0 && release.FromDeploy != release.DeployID &&
		release.ImageSource.isValid()
	if !isValid {
		return nil, ErrRefused
	}

	approved, err := loadApproval(ctx, s.db, release.App)
	if err != nil {
		return nil, err
	}
	if approved.exists {
		if err := s.checkReleaseSource(ctx, release); err != nil {
			return nil, err
		}
	}

	target, isCopied, err := s.loadOpenableCopy(ctx, release.App, release.FromDeploy)
	if err != nil {
		return nil, err
	}
	if !isCopied {
		return nil, ErrNoCopy
	}
	isSameRelease := target.source.IsSameRelease(release.ImageSource) && target.source.IsSameRelease(release.Source)
	if !isSameRelease {
		return nil, s.refuse(ctx, release)
	}

	hasSealed, err := s.hasSealedValues(ctx, release.App, target)
	if err != nil {
		return nil, err
	}
	if hasSealed {
		if err := s.checkRollbackApproval(ctx, release); err != nil {
			return nil, err
		}
	}

	values, err := s.openCopy(release.App, release.FromDeploy, target)
	if err != nil {
		return nil, err
	}
	if err := s.storeCopy(ctx, release.App, release.DeployID, target.source, values); err != nil {
		return nil, err
	}

	event := Event{At: s.now(), Type: EventRollbackReleased, Source: SourceKeys, Subject: release.App,
		Detail: fmt.Sprintf("deploy %d from deploy %d", release.DeployID, release.FromDeploy)}
	if err := s.record(ctx, event); err != nil {
		return nil, err
	}
	if err := s.recordSealedReleases(ctx, release, values); err != nil {
		return nil, err
	}

	return values, nil
}

// checkRollbackApproval refuses a rollback the admin didn't approve in the
// last few minutes.
func (s *Service) checkRollbackApproval(ctx context.Context, release ReleaseRequest) error {
	var approvedAt int64
	err := s.db.QueryRowContext(ctx, "SELECT approved_at FROM rollback_approvals WHERE app = ? AND deploy_id = ?",
		release.App, release.FromDeploy).Scan(&approvedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	isFresh := err == nil && s.now().Sub(time.Unix(approvedAt, 0)) < rollbackApprovalLifetime
	if isFresh {
		return nil
	}

	event := Event{At: s.now(), Type: EventRollbackRefused, Source: SourceKeys, Subject: release.App,
		Detail: fmt.Sprintf("deploy %d from deploy %d", release.DeployID, release.FromDeploy)}
	return errors.Join(ErrRollbackNotApproved, s.record(ctx, event))
}

// hasSealedValues reports whether the app has a sealed variable now, or had one
// in the release a rollback goes back to.
func (s *Service) hasSealedValues(ctx context.Context, app string, target releaseCopy) (bool, error) {
	if target.hasSealed {
		return true, nil
	}

	stored, err := loadVariables(ctx, s.db, app)
	if err != nil {
		return false, err
	}

	return hasSealed(stored), nil
}

// ApproveRollback lets a rollback of app to deployID get its values. On an app
// with a sealed variable now or in that release, it needs a confirmed session,
// as any change to the values a running app sees does, and is recorded. Other
// apps need only a live session and no approval.
func (s *Service) ApproveRollback(ctx context.Context, token, ip, app string, deployID int64) error {
	session, err := s.liveSession(ctx, token)
	if err != nil {
		return err
	}
	if !appNamePattern.MatchString(app) || deployID <= 0 {
		return ErrRefused
	}

	target, _, err := loadCopy(ctx, s.db, app, deployID)
	if err != nil {
		return err
	}
	hasSealed, err := s.hasSealedValues(ctx, app, target)
	if err != nil || !hasSealed {
		return err
	}
	if !s.isConfirmed(session) {
		return ErrNotConfirmed
	}

	_, err = s.db.ExecContext(ctx,
		"INSERT OR REPLACE INTO rollback_approvals (app, deploy_id, approved_at) VALUES (?, ?, ?)", app, deployID, s.now().Unix())
	if err != nil {
		return err
	}

	return s.record(ctx, Event{At: s.now(), Type: EventRollbackApproved, Source: SourceKeys, IP: ip, Subject: app,
		Detail: "deploy " + strconv.FormatInt(deployID, 10)})
}

// KeepCopies drops the copies of an app's deploys that aren't listed: the
// agent lists the releases whose images it still keeps.
func (s *Service) KeepCopies(ctx context.Context, app string, deployIDs []int64) error {
	if !appNamePattern.MatchString(app) {
		return ErrRefused
	}

	rows, err := s.db.QueryContext(ctx, "SELECT deploy_id FROM release_copies WHERE app = ?", app)
	if err != nil {
		return err
	}
	var dropped []int64
	for rows.Next() {
		var deployID int64
		if err := rows.Scan(&deployID); err != nil {
			rows.Close()
			return err
		}
		if !slices.Contains(deployIDs, deployID) {
			dropped = append(dropped, deployID)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, deployID := range dropped {
		if _, err := s.db.ExecContext(ctx, "DELETE FROM release_copies WHERE app = ? AND deploy_id = ?", app, deployID); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, "DELETE FROM rollback_approvals WHERE app = ? AND deploy_id = ?", app, deployID); err != nil {
			return err
		}
	}
	if len(dropped) == 0 {
		return nil
	}

	return s.record(ctx, Event{At: s.now(), Type: EventCopiesDropped, Source: SourceKeys, Subject: app,
		Count: len(dropped), Detail: "pruned"})
}

// ForgetCopies deletes every copy and rollback approval. Root uses it in
// assume-breach, which deletes the images they belong to.
func (s *Service) ForgetCopies(ctx context.Context) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM release_copies")
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM rollback_approvals"); err != nil {
		return err
	}

	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return err
	}

	return s.record(ctx, Event{At: s.now(), Type: EventCopiesDropped, Source: SourceKeys, Count: int(count), Detail: "breach"})
}

// CopyDifferences names the variables whose saved value differs from the one
// the deploy's container was given: changed, added or deleted since. Values
// never leave. TouchesBuild says redeploying the change needs a build.
func (s *Service) CopyDifferences(ctx context.Context, app string, deployID int64) ([]ChangedVariable, error) {
	if !appNamePattern.MatchString(app) || deployID <= 0 {
		return nil, ErrRefused
	}

	target, isCopied, err := s.loadOpenableCopy(ctx, app, deployID)
	if err != nil || !isCopied {
		return []ChangedVariable{}, err
	}
	copied, err := s.openCopy(app, deployID, target)
	if err != nil {
		return nil, err
	}
	stored, err := loadVariables(ctx, s.db, app)
	if err != nil {
		return nil, err
	}

	ranWith := map[string]string{}
	for _, variable := range copied {
		ranWith[variable.Name] = variable.Value
	}
	saved := map[string]string{}
	for name, variable := range stored {
		if !PhaseRun.includes(variable.scope) {
			continue
		}
		plaintext, err := s.openSealed(variablePurpose(app, name), variable.value)
		if err != nil {
			return nil, err
		}
		saved[name] = string(plaintext)
	}

	return differences(ranWith, saved, stored), nil
}

// differences names what differs between the values a release ran with and
// the saved ones, sorted.
func differences(ranWith, saved map[string]string, stored map[string]storedVariable) []ChangedVariable {
	names := map[string]bool{}
	for name := range ranWith {
		names[name] = true
	}
	for name := range saved {
		names[name] = true
	}

	changed := []ChangedVariable{}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		ranValue, didRunWith := ranWith[name]
		savedValue, isSaved := saved[name]
		isSame := didRunWith == isSaved && ranValue == savedValue
		if isSame {
			continue
		}
		changed = append(changed, ChangedVariable{Name: name, TouchesBuild: stored[name].scope.reachesBuild()})
	}

	return changed
}

// storeCopy seals values as the copy of what deployID's container got. It
// replaces an earlier copy for the deploy, and drops the app's oldest copies
// past the limit.
func (s *Service) storeCopy(ctx context.Context, app string, deployID int64, source AppSource, values []ReleasedVariable) error {
	encoded, err := json.Marshal(values)
	if err != nil {
		return err
	}
	value, err := s.keys.seal(copyPurpose(app, deployID), encoded)
	if err != nil {
		return err
	}
	hasSealed := slices.ContainsFunc(values, func(variable ReleasedVariable) bool { return variable.IsSealed })

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		INSERT OR REPLACE INTO release_copies
			(app, deploy_id, repository, branch, root_directory, repository_id, key_version, value_set, has_sealed, released_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		app, deployID, source.Repository, source.Branch, source.RootDirectory, source.RepositoryID,
		value.version, value.ciphertext, hasSealed, s.now().Unix())
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		DELETE FROM release_copies WHERE app = ? AND deploy_id NOT IN
			(SELECT deploy_id FROM release_copies WHERE app = ? ORDER BY deploy_id DESC LIMIT ?)`,
		app, app, maxCopiesPerApp)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// loadOpenableCopy loads a deploy's copy, and reports none when it was sealed
// with a master key that isn't loaded, as after `sudo tero reset-login`
// replaced a key that no longer opened: the values it held are gone. A restart
// then gets the saved values, which fail on their own if they were lost too,
// and a rollback to it is refused.
func (s *Service) loadOpenableCopy(ctx context.Context, app string, deployID int64) (releaseCopy, bool, error) {
	stored, isCopied, err := loadCopy(ctx, s.db, app, deployID)
	if err != nil || !isCopied {
		return releaseCopy{}, false, err
	}
	if _, isLoaded := s.keys[stored.value.version]; !isLoaded {
		return releaseCopy{}, false, nil
	}

	return stored, true, nil
}

func (s *Service) openCopy(app string, deployID int64, stored releaseCopy) ([]ReleasedVariable, error) {
	plaintext, err := s.openSealed(copyPurpose(app, deployID), stored.value)
	if err != nil {
		return nil, err
	}

	values := []ReleasedVariable{}
	if err := json.Unmarshal(plaintext, &values); err != nil {
		return nil, err
	}

	return values, nil
}

// recordSealedReleases records each sealed value about to leave, before it
// does: an unrecorded release doesn't happen.
func (s *Service) recordSealedReleases(ctx context.Context, release ReleaseRequest, values []ReleasedVariable) error {
	detail := fmt.Sprintf("%s:%d", release.Phase, release.DeployID)
	for _, variable := range values {
		if !variable.IsSealed {
			continue
		}
		event := Event{At: s.now(), Type: EventSealedVariableReleased, Source: SourceKeys,
			Subject: variableSubject(release.App, variable.Name), Detail: detail}
		if err := s.record(ctx, event); err != nil {
			return err
		}
	}

	return nil
}

// refuse records a refused release and returns why.
func (s *Service) refuse(ctx context.Context, release ReleaseRequest) error {
	event := Event{At: s.now(), Type: EventVariablesRefused, Source: SourceKeys, Subject: release.App,
		Detail: "deploy " + strconv.FormatInt(release.DeployID, 10)}
	return errors.Join(ErrSourceNotApproved, s.record(ctx, event))
}

func loadCopy(ctx context.Context, db variableReader, app string, deployID int64) (releaseCopy, bool, error) {
	var loaded releaseCopy
	err := db.QueryRowContext(ctx, `
		SELECT repository, branch, root_directory, repository_id, key_version, value_set, has_sealed
		FROM release_copies WHERE app = ? AND deploy_id = ?`, app, deployID).
		Scan(&loaded.source.Repository, &loaded.source.Branch, &loaded.source.RootDirectory, &loaded.source.RepositoryID,
			&loaded.value.version, &loaded.value.ciphertext, &loaded.hasSealed)
	if errors.Is(err, sql.ErrNoRows) {
		return releaseCopy{}, false, nil
	}

	return loaded, err == nil, err
}

// forgetLostCopies deletes the copies sealed with a master key that isn't
// loaded: they can't open, and key rotation can't re-seal them.
func (s *Service) forgetLostCopies(ctx context.Context) error {
	versions := slices.Collect(maps.Keys(s.keys))
	if len(versions) == 0 {
		return nil
	}

	placeholders := strings.Repeat("?, ", len(versions)-1) + "?"
	args := make([]any, len(versions))
	for i, version := range versions {
		args[i] = version
	}
	_, err := s.db.ExecContext(ctx, "DELETE FROM release_copies WHERE key_version NOT IN ("+placeholders+")", args...)
	return err
}

// resealCopies re-seals every copy under the newest key.
func (s *Service) resealCopies(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT app, deploy_id, key_version, value_set FROM release_copies")
	if err != nil {
		return err
	}

	type row struct {
		app      string
		deployID int64
		value    sealed
	}
	var copies []row
	for rows.Next() {
		var copied row
		if err := rows.Scan(&copied.app, &copied.deployID, &copied.value.version, &copied.value.ciphertext); err != nil {
			rows.Close()
			return err
		}
		copies = append(copies, copied)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, copied := range copies {
		resealed, err := s.reseal(copyPurpose(copied.app, copied.deployID), copied.value)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE release_copies SET key_version = ?, value_set = ? WHERE app = ? AND deploy_id = ?",
			resealed.version, resealed.ciphertext, copied.app, copied.deployID)
		if err != nil {
			return err
		}
	}

	return nil
}
