package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/leanhanc/tero/internal/deploylog"
	"github.com/leanhanc/tero/internal/keys"
)

func (d testDashboard) insertApp(t *testing.T, name, deployState string) {
	t.Helper()

	result, err := d.db.Exec("INSERT INTO apps (name, display_name, repository, branch, created_at) VALUES (?, ?, 'https://github.com/o/r', 'main', 1)", name, "The "+name)
	if err != nil {
		t.Fatal(err)
	}
	appID, _ := result.LastInsertId()
	if _, err := d.db.Exec("INSERT INTO deploys (app_id, state, queued_at) VALUES (?, ?, 1)", appID, deployState); err != nil {
		t.Fatal(err)
	}
}

func TestAppRoutesNeedSession(t *testing.T) {
	d := newTestDashboard(t)

	for _, response := range []int{
		d.get("/api/apps").Code,
		d.post("/api/apps", map[string]string{"name": "api"}).Code,
		d.post("/api/apps/api/deploys", map[string]string{}).Code,
		d.post("/api/apps/api/display-name", map[string]string{"displayName": "x"}).Code,
		d.get("/api/deploys/1/log").Code,
		d.get("/api/server-settings").Code,
		d.post("/api/server-settings", map[string]int{"releasesKept": 1}).Code,
	} {
		if response != http.StatusUnauthorized {
			t.Errorf("status without a session = %d, want 401", response)
		}
	}
}

// apps: Invalid name, Invalid display name. Both are checked before
// anything is fetched.
func TestCreateAppPointsAtTheInvalidField(t *testing.T) {
	d := newTestDashboard(t)
	session := d.setUp(t)

	cases := map[string]map[string]string{
		"name":        {"repository": "https://github.com/o/r", "branch": "main", "displayName": "My App", "name": "My.App"},
		"displayName": {"repository": "https://github.com/o/r", "branch": "main", "displayName": " ", "name": "my-app"},
	}
	for field, newApp := range cases {
		response := d.post("/api/apps", newApp, session)

		var body struct{ Error, Field string }
		json.Unmarshal(response.Body.Bytes(), &body)
		if response.Code != http.StatusUnprocessableEntity || body.Field != field {
			t.Errorf("response = %d %s, want 422 on %s", response.Code, response.Body, field)
		}
	}
}

// apps: Rename an app
func TestChangeDisplayName(t *testing.T) {
	d := newTestDashboard(t)
	session := d.setUp(t)
	d.insertApp(t, "api", "live")

	renamed := d.post("/api/apps/api/display-name", map[string]string{"displayName": "  Shop API "}, session)
	if renamed.Code != http.StatusNoContent {
		t.Fatalf("rename = %d %s, want 204", renamed.Code, renamed.Body)
	}
	detail := d.get("/api/apps/api", session)
	if !strings.Contains(detail.Body.String(), `"name":"api","displayName":"Shop API"`) {
		t.Fatalf("detail = %s", detail.Body)
	}

	if missing := d.post("/api/apps/nope/display-name", map[string]string{"displayName": "x"}, session); missing.Code != http.StatusNotFound {
		t.Fatalf("rename unknown app = %d, want 404", missing.Code)
	}
}

// apps: Not a GitHub URL (v5.0.0-1.3.6)
func TestLookupRefusesOtherHosts_v5_0_0_1_3_6(t *testing.T) {
	d := newTestDashboard(t)
	session := d.setUp(t)

	response := d.post("/api/repositories/lookup", map[string]string{"url": "http://169.254.169.254/latest"}, session)

	var body struct{ Error, Field string }
	json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != http.StatusUnprocessableEntity || body.Field != "repository" {
		t.Fatalf("response = %d %s, want 422 on repository", response.Code, response.Body)
	}
}

// deployments: Redeploy while deploying
func TestRedeployQueuesBehindARunningDeploy(t *testing.T) {
	d := newTestDashboard(t)
	session := d.setUp(t)
	d.insertApp(t, "api", "building")

	for range 2 {
		response := d.post("/api/apps/api/deploys", map[string]string{}, session)
		if response.Code != http.StatusAccepted {
			t.Fatalf("redeploy = %d %s, want 202", response.Code, response.Body)
		}
	}

	var queued int
	var trigger string
	d.db.QueryRow("SELECT count(*), max(trigger_type) FROM deploys WHERE state = 'queued'").Scan(&queued, &trigger)
	if queued != 1 || trigger != "manual" {
		t.Errorf("queued deploys = %d (%s), want one manual deploy behind the running one", queued, trigger)
	}
}

// deployments: Deploy on push turned off
func TestSettingsChangeOnlyWhatTheyName(t *testing.T) {
	d := newTestDashboard(t)
	session := d.setUp(t)
	d.insertApp(t, "api", "live")

	response := d.post("/api/apps/api/settings", map[string]bool{"deployOnPush": false}, session)
	if response.Code != http.StatusNoContent {
		t.Fatalf("settings = %d %s", response.Code, response.Body)
	}

	var runTogether, deployOnPush bool
	d.db.QueryRow("SELECT run_together, deploy_on_push FROM apps WHERE name = 'api'").Scan(&runTogether, &deployOnPush)
	if !runTogether || deployOnPush {
		t.Errorf("run_together = %v, deploy_on_push = %v; want true, false", runTogether, deployOnPush)
	}
}

// deployments: Setting out of range / Setting lowered
func TestReleasesKeptSettingIsCheckedAndDeploysNothing(t *testing.T) {
	d := newTestDashboard(t)
	session := d.setUp(t)
	d.insertApp(t, "api", "live")

	if got := d.get("/api/server-settings", session).Body.String(); !strings.Contains(got, `"releasesKept":3`) {
		t.Errorf("default settings = %s", got)
	}
	for _, outOfRange := range []int{0, 11} {
		response := d.post("/api/server-settings", map[string]int{"releasesKept": outOfRange}, session)
		if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), `"field":"releasesKept"`) {
			t.Errorf("releasesKept %d = %d %s, want 422 on the field", outOfRange, response.Code, response.Body)
		}
	}
	if response := d.post("/api/server-settings", map[string]int{"releasesKept": 1}, session); response.Code != http.StatusNoContent {
		t.Fatalf("save = %d %s", response.Code, response.Body)
	}

	var releasesKept, deployCount int
	d.db.QueryRow("SELECT releases_kept FROM server_settings").Scan(&releasesKept)
	d.db.QueryRow("SELECT count(*) FROM deploys").Scan(&deployCount)
	if releasesKept != 1 || deployCount != 1 {
		t.Errorf("releases_kept = %d, deploys = %d; want 1 and no new deploy", releasesKept, deployCount)
	}
}

// Only an earlier release with its image, while no deploy runs, can be
// rolled back to.
func TestDeploysSayWhetherTheyCanBeRolledBackTo(t *testing.T) {
	d := newTestDashboard(t)
	session := d.setUp(t)
	d.insertApp(t, "api", "superseded")
	for _, row := range []struct {
		state       string
		isImageKept int
	}{{"superseded", 0}, {"failed", 1}, {"live", 1}} {
		_, err := d.db.Exec("INSERT INTO deploys (app_id, state, image, image_kept, queued_at) VALUES (1, ?, 'localhost/tero/api:deploy-1', ?, 1)", row.state, row.isImageKept)
		if err != nil {
			t.Fatal(err)
		}
	}
	d.db.Exec("UPDATE deploys SET image = 'localhost/tero/api:deploy-1', image_kept = 1 WHERE id = 1")

	blockers := func() map[float64]string {
		var detail struct{ Deploys []map[string]any }
		json.Unmarshal(d.get("/api/apps/api", session).Body.Bytes(), &detail)
		found := map[float64]string{}
		for _, deploy := range detail.Deploys {
			found[deploy["id"].(float64)] = deploy["rollbackBlocker"].(string)
		}
		return found
	}

	got := blockers()
	want := map[float64]string{1: "", 2: "imageRemoved", 3: "notSuccessful", 4: "live"}
	for id, blocker := range want {
		if got[id] != blocker {
			t.Errorf("deploy %v blocker = %q, want %q", id, got[id], blocker)
		}
	}

	d.db.Exec("INSERT INTO deploys (app_id, state, queued_at) VALUES (1, 'building', 2)")
	if got := blockers()[1]; got != "deployInProgress" {
		t.Errorf("deploy 1 while one builds = %q, want deployInProgress", got)
	}
}

// rollback: Roll back to a previous release, Deploy in progress, Image no
// longer kept
func TestRollbackQueuesADeployOrSaysWhyNot(t *testing.T) {
	d := newTestDashboard(t)
	session := d.setUp(t)
	d.insertApp(t, "api", "superseded")
	d.db.Exec("UPDATE deploys SET image = 'localhost/tero/api:deploy-1', image_kept = 1 WHERE id = 1")
	d.db.Exec("INSERT INTO deploys (app_id, state, image, image_kept, queued_at) VALUES (1, 'live', 'localhost/tero/api:deploy-2', 1, 1)")

	if response := d.post("/api/apps/api/deploys/2/rollback", map[string]any{}, session); response.Code != http.StatusConflict {
		t.Errorf("rollback to the live deploy = %d, want 409", response.Code)
	}
	if response := d.post("/api/apps/nope/deploys/1/rollback", map[string]any{}, session); response.Code != http.StatusNotFound {
		t.Errorf("rollback of an unknown app = %d, want 404", response.Code)
	}
	if response := d.post("/api/apps/api/deploys/1/rollback", map[string]any{}); response.Code != http.StatusUnauthorized {
		t.Errorf("rollback without a session = %d, want 401", response.Code)
	}

	if response := d.post("/api/apps/api/deploys/1/rollback", map[string]any{}, session); response.Code != http.StatusAccepted {
		t.Fatalf("rollback = %d %s, want 202", response.Code, response.Body)
	}
	var trigger string
	var rollbackOf int64
	d.db.QueryRow("SELECT trigger_type, rollback_of FROM deploys WHERE state = 'queued'").Scan(&trigger, &rollbackOf)
	if trigger != "rollback" || rollbackOf != 1 {
		t.Errorf("queued %q of %d, want a rollback of deploy 1", trigger, rollbackOf)
	}

	again := d.post("/api/apps/api/deploys/1/rollback", map[string]any{}, session)
	if again.Code != http.StatusConflict || !strings.Contains(again.Body.String(), "in progress") {
		t.Errorf("rollback while one is queued = %d %s, want 409 saying a deploy is in progress", again.Code, again.Body)
	}
}

// rollback: Rollback without a fresh check
func TestRollbackOfSealedValuesNeedsAConfirmedSession(t *testing.T) {
	d := newTestDashboard(t)
	session := d.setUp(t)
	d.insertApp(t, "api", "superseded")
	d.db.Exec("UPDATE deploys SET image = 'localhost/tero/api:deploy-1', image_kept = 1 WHERE id = 1")
	d.db.Exec("INSERT INTO deploys (app_id, state, image, image_kept, queued_at) VALUES (1, 'live', 'localhost/tero/api:deploy-2', 1, 1)")
	saved := d.putVariables(map[string]any{"changes": []any{change("API_KEY", "secret", keys.ScopeRuntime, true)}}, session)
	if saved.Code != http.StatusNoContent {
		t.Fatalf("seal = %d %s", saved.Code, saved.Body)
	}

	*d.now = d.now.Add(6 * time.Minute)
	refused := d.post("/api/apps/api/deploys/1/rollback", map[string]any{}, session)
	if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), notConfirmedCode) {
		t.Errorf("rollback on an unconfirmed session = %d %s, want 403 asking to confirm", refused.Code, refused.Body)
	}
	if count, _ := d.deployRows(t); count != 0 {
		t.Errorf("a refused rollback queued %d deploys", count)
	}
}

func TestListAndGetApps(t *testing.T) {
	d := newTestDashboard(t)
	session := d.setUp(t)
	d.insertApp(t, "api", "live")

	list := d.get("/api/apps", session)
	if !strings.Contains(list.Body.String(), `"displayName":"The api","address":"https://api.203.0.113.10.nip.io"`) ||
		!strings.Contains(list.Body.String(), `"latestState":"live"`) {
		t.Fatalf("list = %s", list.Body)
	}

	if missing := d.get("/api/apps/nope", session); missing.Code != http.StatusNotFound {
		t.Fatalf("unknown app = %d, want 404", missing.Code)
	}
}

// build-pipeline: Failed build log kept
func TestLogStreamSendsTheLogThenTheFinalState(t *testing.T) {
	d := newTestDashboard(t)
	session := d.setUp(t)
	d.insertApp(t, "api", "failed")
	if err := os.WriteFile(deploylog.Path(d.logDir, 1), []byte("#1 ERROR: <b>boom</b>\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	response := d.get("/api/deploys/1/log", session)

	want := "event: log\ndata: \"#1 ERROR: \\u003cb\\u003eboom\\u003c/b\\u003e\\n\"\n\nevent: done\ndata: \"failed\"\n\n"
	if response.Header().Get("Content-Type") != "text/event-stream" || response.Body.String() != want {
		t.Fatalf("stream = %q", response.Body)
	}
}

// Audit finding TERO-10: a log stream outlived the session that opened it.
func TestLogStreamEndsWithItsSession_v5_0_0_7_4_1(t *testing.T) {
	original := sessionRecheckInterval
	sessionRecheckInterval = 10 * time.Millisecond
	t.Cleanup(func() { sessionRecheckInterval = original })

	d := newTestDashboard(t)
	session := d.setUp(t)
	d.insertApp(t, "api", "building")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "https://dash.example.com/api/deploys/1/log", nil)
	request.RemoteAddr = "198.51.100.7:51000"
	request.AddCookie(session)
	recorder := httptest.NewRecorder()
	streamEnded := make(chan struct{})
	go func() {
		d.handler.ServeHTTP(recorder, request)
		close(streamEnded)
	}()

	time.Sleep(100 * time.Millisecond)
	if response := d.post("/api/logout", map[string]string{}, session); response.Code != http.StatusNoContent {
		t.Fatalf("logout = %d", response.Code)
	}

	select {
	case <-streamEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream went on after logout")
	}
	if ctx.Err() != nil || recorder.Code != http.StatusOK || strings.Contains(recorder.Body.String(), "event: ") {
		t.Errorf("stream = %d %q, ctx %v", recorder.Code, recorder.Body, ctx.Err())
	}
}
