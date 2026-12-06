package keys

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// pinnedSource is testSource with the id the agent finds on GitHub.
var pinnedSource = AppSource{Repository: testSource.Repository, Branch: testSource.Branch, RepositoryID: testRepositoryID}

// renamedSource is the same repository after a rename on GitHub.
var renamedSource = AppSource{Repository: "https://github.com/acme/shop-renamed", Branch: "main", RepositoryID: testRepositoryID}

func (env testEnv) startDeploy(deployID int64, source AppSource) ([]ReleasedVariable, error) {
	return env.agent().ReleaseVariables(context.Background(), ReleaseRequest{App: testApp, Source: source, Phase: PhaseRun, DeployID: deployID})
}

func (env testEnv) rollBack(deployID, fromDeploy int64, current, image AppSource) ([]ReleasedVariable, error) {
	return env.agent().ReleaseVariables(context.Background(), ReleaseRequest{
		App: testApp, Source: current, Phase: PhaseRun, DeployID: deployID, FromDeploy: fromDeploy, ImageSource: image,
	})
}

func mustValue(t *testing.T, released []ReleasedVariable, err error, name string) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	for _, variable := range released {
		if variable.Name == name {
			return variable.Value
		}
	}
	return ""
}

// An app with no variables restarted after reset-login replaced a master key
// that no longer opened, since its copy was sealed with the old key.
func TestCopyUnderALostKeyCountsAsNone(t *testing.T) {
	env := newTestEnv(t, map[int][]byte{1: testKey(1)})
	env.setUp(t)
	if _, err := env.startDeploy(100, pinnedSource); err != nil {
		t.Fatal(err)
	}
	if _, err := env.startDeploy(101, pinnedSource); err != nil {
		t.Fatal(err)
	}

	env.service.keys[2] = testKey(2)
	delete(env.service.keys, 1)

	released, err := env.startDeploy(101, pinnedSource)
	if err != nil || len(released) != 0 {
		t.Errorf("restart of an app with no variables = %v, %v, want it to start with none", released, err)
	}
	if _, err := env.rollBack(102, 100, pinnedSource, pinnedSource); !errors.Is(err, ErrNoCopy) {
		t.Errorf("rollback to a release copied under the lost key: err = %v, want no copy", err)
	}
}

// key-service: Restart after a reboot
func TestRestartGetsTheValuesTheDeployWentLiveWith(t *testing.T) {
	env := newTestEnv(t, map[int][]byte{1: testKey(1)})
	env.setUp(t)
	env.mustSave(t, setVariable("GREETING", "hello", ScopeRuntime))
	released, err := env.startDeploy(100, pinnedSource)
	if got := mustValue(t, released, err, "GREETING"); got != "hello" {
		t.Fatalf("first start = %q", got)
	}

	env.mustSave(t, setVariable("GREETING", "bye", ScopeRuntime))
	released, err = env.startDeploy(100, pinnedSource)
	if got := mustValue(t, released, err, "GREETING"); got != "hello" {
		t.Errorf("restart of the same deploy = %q, want hello", got)
	}
	released, err = env.startDeploy(101, pinnedSource)
	if got := mustValue(t, released, err, "GREETING"); got != "bye" {
		t.Errorf("a new deploy = %q, want bye", got)
	}
}

// key-service: Copy moved to another deploy
func TestCopyOpensOnlyForItsDeploy(t *testing.T) {
	env := newTestEnv(t, map[int][]byte{1: testKey(1)})
	env.setUp(t)
	env.mustSave(t, setVariable("GREETING", "hello", ScopeRuntime))
	if _, err := env.startDeploy(100, pinnedSource); err != nil {
		t.Fatal(err)
	}

	_, err := env.service.db.Exec(`
		INSERT INTO release_copies (app, deploy_id, repository, branch, root_directory, repository_id, key_version, value_set, has_sealed, released_at)
		SELECT app, 200, repository, branch, root_directory, repository_id, key_version, value_set, has_sealed, released_at
		FROM release_copies WHERE deploy_id = 100`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.startDeploy(200, pinnedSource); err == nil {
		t.Error("a copy moved to another deploy opened")
	}
}

// key-service: Copy after a rename, Copy for another source; rollback: Roll
// back to a previous release
func TestRollbackGetsItsTargetsValues(t *testing.T) {
	env := newTestEnv(t, map[int][]byte{1: testKey(1)})
	env.setUp(t)
	env.mustSave(t, setVariable("GREETING", "hello", ScopeRuntime))
	if _, err := env.startDeploy(100, pinnedSource); err != nil {
		t.Fatal(err)
	}
	env.mustSave(t, setVariable("GREETING", "bye", ScopeRuntime))

	anotherRepository := AppSource{Repository: pinnedSource.Repository, Branch: "main", RepositoryID: 9999}
	anotherFolder := AppSource{Repository: pinnedSource.Repository, Branch: "main", RootDirectory: "web", RepositoryID: testRepositoryID}
	for name, image := range map[string]AppSource{"another repository": anotherRepository, "another folder": anotherFolder} {
		if _, err := env.rollBack(110, 100, pinnedSource, image); !errors.Is(err, ErrSourceNotApproved) {
			t.Errorf("rollback to an image from %s: err = %v", name, err)
		}
	}
	if countOf(env.eventTypes(t), EventVariablesRefused) != 2 {
		t.Errorf("refusals recorded: %v", env.eventTypes(t))
	}
	if _, err := env.rollBack(110, 999, pinnedSource, pinnedSource); !errors.Is(err, ErrNoCopy) {
		t.Errorf("rollback to a deploy with no copy: err = %v", err)
	}

	released, err := env.rollBack(110, 100, pinnedSource, pinnedSource)
	if got := mustValue(t, released, err, "GREETING"); got != "hello" {
		t.Errorf("rollback = %q, want hello", got)
	}
	released, err = env.startDeploy(110, pinnedSource)
	if got := mustValue(t, released, err, "GREETING"); got != "hello" {
		t.Errorf("restart of the rollback = %q, want hello", got)
	}
	if countOf(env.eventTypes(t), EventRollbackReleased) != 1 {
		t.Errorf("rollback releases recorded: %v", env.eventTypes(t))
	}
}

// key-service: Copy after a rename. The source's URL changed with the rename
// and the admin approved it; the image still names the old one.
func TestRollbackAfterARename(t *testing.T) {
	env := newTestEnv(t, map[int][]byte{1: testKey(1)})
	env.setUp(t)
	ctx := context.Background()
	env.mustSave(t, setVariable("GREETING", "hello", ScopeRuntime))
	if _, err := env.startDeploy(100, pinnedSource); err != nil {
		t.Fatal(err)
	}
	if err := env.dashboard.ApproveSource(ctx, *env.session, adminIP, testApp, AppSource{Repository: renamedSource.Repository, Branch: "main"}); err != nil {
		t.Fatal(err)
	}

	released, err := env.rollBack(110, 100, renamedSource, pinnedSource)
	if got := mustValue(t, released, err, "GREETING"); got != "hello" {
		t.Errorf("rollback after a rename = %q, want hello", got)
	}
}

// key-service: Dashboard asks for a copy
func TestOnlyTheAgentGetsCopies(t *testing.T) {
	env := newTestEnv(t, map[int][]byte{1: testKey(1)})
	env.setUp(t)
	ctx := context.Background()
	env.mustSave(t, setVariable("GREETING", "hello", ScopeRuntime))
	if _, err := env.startDeploy(100, pinnedSource); err != nil {
		t.Fatal(err)
	}

	rollback := ReleaseRequest{App: testApp, Source: pinnedSource, Phase: PhaseRun, DeployID: 110, FromDeploy: 100, ImageSource: pinnedSource}
	for name, client := range map[string]*Client{"dashboard": env.dashboard, "root": env.root} {
		if _, err := client.ReleaseVariables(ctx, rollback); !errors.Is(err, ErrRefused) {
			t.Errorf("%s asked for a copy: err = %v", name, err)
		}
		if _, err := client.CopyDifferences(ctx, testApp, 100); !errors.Is(err, ErrRefused) {
			t.Errorf("%s asked for differences: err = %v", name, err)
		}
		if err := client.KeepCopies(ctx, testApp, nil); !errors.Is(err, ErrRefused) {
			t.Errorf("%s dropped copies: err = %v", name, err)
		}
	}
	if err := env.dashboard.ForgetCopies(ctx); !errors.Is(err, ErrRefused) {
		t.Errorf("the dashboard forgot copies: err = %v", err)
	}
}

// rollback: Rollback without a fresh check, Rollback queued by writing the
// database
func TestRollbackOfSealedValuesNeedsAFreshApproval(t *testing.T) {
	env := newTestEnv(t, map[int][]byte{1: testKey(1)})
	secret := env.setUp(t)
	ctx := context.Background()
	env.mustSave(t, sealVariable("API_KEY", "old-key"))
	if _, err := env.startDeploy(100, pinnedSource); err != nil {
		t.Fatal(err)
	}

	if _, err := env.rollBack(110, 100, pinnedSource, pinnedSource); !errors.Is(err, ErrRollbackNotApproved) {
		t.Errorf("rollback with no approval: err = %v", err)
	}

	env.expireConfirmation()
	if err := env.dashboard.ApproveRollback(ctx, *env.session, adminIP, testApp, 100); !errors.Is(err, ErrNotConfirmed) {
		t.Errorf("approval on an unconfirmed session: err = %v", err)
	}
	if err := env.dashboard.Confirm(ctx, *env.session, Browser{IP: adminIP}, adminPassword, env.code(secret, 0)); err != nil {
		t.Fatal(err)
	}
	if err := env.dashboard.ApproveRollback(ctx, *env.session, adminIP, testApp, 100); err != nil {
		t.Fatal(err)
	}
	released, err := env.rollBack(110, 100, pinnedSource, pinnedSource)
	if got := mustValue(t, released, err, "API_KEY"); got != "old-key" {
		t.Errorf("approved rollback = %q, want old-key", got)
	}

	env.clock.Advance(rollbackApprovalLifetime + time.Second)
	if _, err := env.rollBack(111, 100, pinnedSource, pinnedSource); !errors.Is(err, ErrRollbackNotApproved) {
		t.Errorf("rollback after the approval expired: err = %v", err)
	}
	types := env.eventTypes(t)
	if countOf(types, EventRollbackApproved) != 1 || countOf(types, EventRollbackReleased) != 1 || countOf(types, EventRollbackRefused) != 2 {
		t.Errorf("events = %v", types)
	}
}

// Apps with no sealed variable roll back on a live session, with nothing to
// approve.
func TestRollbackOfPlainValuesNeedsNoApproval(t *testing.T) {
	env := newTestEnv(t, map[int][]byte{1: testKey(1)})
	env.setUp(t)
	ctx := context.Background()
	env.mustSave(t, setVariable("GREETING", "hello", ScopeRuntime))
	if _, err := env.startDeploy(100, pinnedSource); err != nil {
		t.Fatal(err)
	}

	env.expireConfirmation()
	if err := env.dashboard.ApproveRollback(ctx, *env.session, adminIP, testApp, 100); err != nil {
		t.Errorf("approval on a live session: %v", err)
	}
	if countOf(env.eventTypes(t), EventRollbackApproved) != 0 {
		t.Errorf("an approval was recorded for an app with no sealed variable")
	}
}

// key-service: Pruned image; security-log: Rollback recorded
func TestCopiesGoWithTheirImages(t *testing.T) {
	env := newTestEnv(t, map[int][]byte{1: testKey(1)})
	env.setUp(t)
	ctx := context.Background()
	env.mustSave(t, setVariable("GREETING", "hello", ScopeRuntime))
	for deployID := int64(1); deployID <= maxCopiesPerApp+2; deployID++ {
		if _, err := env.startDeploy(deployID, pinnedSource); err != nil {
			t.Fatal(err)
		}
	}
	if kept := copiedDeploys(t, env); len(kept) != maxCopiesPerApp || kept[0] != 3 {
		t.Errorf("copies after %d deploys = %v, want the newest %d", maxCopiesPerApp+2, kept, maxCopiesPerApp)
	}

	if err := env.agent().KeepCopies(ctx, testApp, []int64{13, 14}); err != nil {
		t.Fatal(err)
	}
	if kept := copiedDeploys(t, env); !slices.Equal(kept, []int64{13, 14}) {
		t.Errorf("copies after pruning = %v, want [13 14]", kept)
	}
	if _, err := env.rollBack(20, 12, pinnedSource, pinnedSource); !errors.Is(err, ErrNoCopy) {
		t.Errorf("rollback to a pruned release: err = %v", err)
	}

	if err := env.root.ForgetCopies(ctx); err != nil {
		t.Fatal(err)
	}
	if kept := copiedDeploys(t, env); len(kept) != 0 {
		t.Errorf("copies after forgetting them = %v", kept)
	}
	if countOf(env.eventTypes(t), EventCopiesDropped) != 2 {
		t.Errorf("events = %v", env.eventTypes(t))
	}
}

func copiedDeploys(t *testing.T, env testEnv) []int64 {
	t.Helper()
	rows, err := env.service.db.Query("SELECT deploy_id FROM release_copies ORDER BY deploy_id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	var deployIDs []int64
	for rows.Next() {
		var deployID int64
		if err := rows.Scan(&deployID); err != nil {
			t.Fatal(err)
		}
		deployIDs = append(deployIDs, deployID)
	}
	return deployIDs
}

// key-service: Rotation re-seals copies
func TestRotationResealsCopies(t *testing.T) {
	env := newTestEnv(t, map[int][]byte{1: testKey(1)})
	env.setUp(t)
	env.mustSave(t, setVariable("GREETING", "hello", ScopeRuntime))
	if _, err := env.startDeploy(100, pinnedSource); err != nil {
		t.Fatal(err)
	}
	env.mustSave(t, setVariable("GREETING", "bye", ScopeRuntime))

	env.service.keys[2] = testKey(2)
	if _, err := env.root.RotateKey(context.Background()); err != nil {
		t.Fatal(err)
	}
	delete(env.service.keys, 1)

	released, err := env.rollBack(110, 100, pinnedSource, pinnedSource)
	if got := mustValue(t, released, err, "GREETING"); got != "hello" {
		t.Errorf("rollback after rotation = %q, want hello", got)
	}
}

// rollback: Rollback after a variable change. Only names leave.
func TestDifferencesNameWhatChangedSinceARelease(t *testing.T) {
	env := newTestEnv(t, map[int][]byte{1: testKey(1)})
	env.setUp(t)
	ctx := context.Background()
	env.mustSave(t, setVariable("GREETING", "hello", ScopeRuntime), setVariable("SAME", "s", ScopeRuntime),
		setVariable("GONE", "g", ScopeRuntime), setVariable("BUILD_ONLY", "b", ScopeBuild))
	if _, err := env.startDeploy(100, pinnedSource); err != nil {
		t.Fatal(err)
	}
	env.mustSave(t, setVariable("GREETING", "bye", ScopeBoth), setVariable("ADDED", "a", ScopeRuntime),
		VariableChange{Name: "GONE", IsRemoved: true}, setVariable("BUILD_ONLY", "changed", ScopeBuild))

	changed, err := env.agent().CopyDifferences(ctx, testApp, 100)
	if err != nil {
		t.Fatal(err)
	}
	want := []ChangedVariable{{Name: "ADDED"}, {Name: "GONE"}, {Name: "GREETING", TouchesBuild: true}}
	if !slices.Equal(changed, want) {
		t.Errorf("differences = %+v, want %+v", changed, want)
	}
}

// rollback: Repository renamed on GitHub, Built from another source
func TestRollbackMatchesTheRepositoryByID(t *testing.T) {
	appSource := AppSource{Repository: "https://github.com/o/new-name", Branch: "main", RootDirectory: "api", RepositoryID: 7}
	cases := map[string]struct {
		image  AppSource
		isSame bool
	}{
		"renamed since":      {AppSource{Repository: "https://github.com/o/old-name", Branch: "main", RootDirectory: "api", RepositoryID: 7}, true},
		"another repository": {AppSource{Repository: "https://github.com/o/new-name", Branch: "main", RootDirectory: "api", RepositoryID: 8}, false},
		"another branch":     {AppSource{Repository: "https://github.com/o/new-name", Branch: "dev", RootDirectory: "api", RepositoryID: 7}, false},
		"another folder":     {AppSource{Repository: "https://github.com/o/new-name", Branch: "main", RootDirectory: "", RepositoryID: 7}, false},
		"no repository id":   {AppSource{Repository: "https://github.com/o/new-name", Branch: "main", RootDirectory: "api"}, false},
		"no label":           {AppSource{}, false},
	}

	for name, c := range cases {
		if got := c.image.IsSameRelease(appSource); got != c.isSame {
			t.Errorf("%s: got %v, want %v", name, got, c.isSame)
		}
	}
}
