//go:build e2e

package e2e

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The e2e build fetches github.com/leanhanc/tero from a snapshot of this
// working tree that scripts/vm-test-repo.sh puts in the VM.
const (
	fixtureRepository = "https://github.com/leanhanc/tero"
	vmRepository      = "/opt/tero-e2e/repos/leanhanc/tero.git"
	redeployBranch    = "e2e-redeploy"
	deployTimeout     = 15 * time.Minute
)

// fixture is one app under e2e/fixtures and what its deploy should end in.
type fixture struct {
	name string
	// answer is part of the live app's response; empty for fixtures that fail.
	answer     string
	failedStep string
	reason     string
}

var fixtures = []fixture{
	{name: "npm", answer: "tero fixture npm on node"},
	{name: "pnpm", answer: "tero fixture pnpm on node"},
	{name: "yarn", answer: "tero fixture yarn on node"},
	{name: "bun", answer: "tero fixture bun on bun"},
	{name: "no-start", failedStep: "building", reason: `Add a "start" script to package.json`},
	{name: "never-listens", failedStep: "starting", reason: "didn't answer HTTP requests within 60 seconds"},
	{name: "build-fails", failedStep: "building", reason: "A build step failed"},
}

type appDetail struct {
	RunTogether bool
	Deploys     []struct {
		ID         int64
		State      string
		FailedStep string
		Reason     string
		CommitSHA  string `json:"commitSha"`
		// RollbackBlocker is empty for a deploy the app can go back to.
		RollbackBlocker string `json:"rollbackBlocker"`
		Trigger         string
		RollbackOf      int64 `json:"rollbackOf"`
	}
}

func testDeploys(t *testing.T) {
	t.Run("apps: Not a GitHub URL (v5.0.0-1.3.6)", testNotGitHubURL)
	t.Run("apps: Default branch suggested", testDefaultBranchSuggested)
	t.Run("apps: Repository or branch not found / Path outside the repository", testCreateRefusals)

	t.Run("apps: Create a web app / build-pipeline: JavaScript package managers and runtimes / No start command / Railpack cannot plan", testFixtures)
	if t.Failed() {
		t.FailNow()
	}

	t.Run("apps: Invalid name / Name taken", testNameRules)
	t.Run("apps: App list / App page", testAppListAndPage)
	t.Run("deployments: App never listens / build-pipeline: Failed build log kept / Log rendered as text", testFailureLogs)
	t.Run("domains: New web app reachable without DNS / HTTP request to an app / Dashboard API on an app host", testAppAddresses)
	t.Run("domains: No route before live", testNoRouteBeforeLive)
	t.Run("process-isolation: Container options / Apps run as different host uids / App port not exposed", testContainerHardening)
	t.Run("process-isolation: Apps can't reach each other directly", testAppsIsolated)
	t.Run("process-isolation: Service sandbox unchanged", testServiceSandboxUnchanged)
	t.Run("build-pipeline: BuildKit lifecycle / No published port or socket / Image available after build", testBuildKitGone)
	t.Run("apps: App process exits", testAppProcessExits)
	t.Run("deployments: Redeploy picks up a new commit / Successful deploy / Redeploy while one is queued", testRedeployNewCommit)
	t.Run("deployments: Failed redeploy", testFailedRedeploy)
	t.Run("deployments: Requests during a deploy", testRequestsDuringDeploy)
	t.Run("deployments: Setting off, deploy succeeds / Setting off, deploy fails", testStopFirst)
	t.Run("deployments: Old images pruned / Setting lowered / Setting out of range", testImageRetention)
	t.Run("rollback: Roll back to a previous release / No build / Deploy in progress / Rollback of an app with no variables / Push after a rollback", testRollback)
	t.Run("rollback: Built from another source / Image swapped in the database", testRollbackTargetRewritten)
	t.Run("process-isolation: Dashboard cannot trigger root work", testAppRoutesNoRootWork)
	t.Run("deployments: Interrupted deploy", testInterruptedDeploy)
}

func fixtureApp(name string) string {
	return "fx-" + name
}

func appAddress(app string) string {
	return app + "." + publicIP + ".nip.io"
}

// createApp creates an app through the dashboard API as the logged-in admin.
func createApp(t *testing.T, name, branch, rootDirectory string) dashboardResponse {
	t.Helper()
	return postDashboard(t, "admin", "/api/apps", map[string]string{
		"repository": fixtureRepository, "branch": branch, "displayName": "Fixture " + name, "name": name, "rootDirectory": rootDirectory,
	})
}

func getApp(t *testing.T, name string) appDetail {
	t.Helper()

	response := getDashboard(t, "admin", "/api/apps/"+name)
	if response.status != 200 {
		t.Fatalf("get %s = %d %s", name, response.status, response.body)
	}
	var detail appDetail
	if err := json.Unmarshal([]byte(response.body), &detail); err != nil {
		t.Fatal(err)
	}
	return detail
}

// waitForDeploy waits until the app's latest deploy is live or failed and
// returns the app.
func waitForDeploy(t *testing.T, name string) appDetail {
	t.Helper()

	var detail appDetail
	waitUntil(t, deployTimeout, func() bool {
		detail = getApp(t, name)
		state := detail.Deploys[0].State
		return state == "live" || state == "failed"
	})
	return detail
}

// fetchApp requests the app's address over HTTPS from inside the VM.
func fetchApp(t *testing.T, app, path string) result {
	t.Helper()
	host := appAddress(app)
	return run(t, fmt.Sprintf("curl -sS -k --max-time 5 --resolve %s:443:127.0.0.1 https://%s%s", host, host, path))
}

func expectField(t *testing.T, response dashboardResponse, field string) {
	t.Helper()
	if response.status != 422 || !strings.Contains(response.body, `"field":"`+field+`"`) {
		t.Errorf("response = %d %s, want 422 on %s", response.status, response.body, field)
	}
}

func testNotGitHubURL(t *testing.T) {
	// The VM's metadata-style address must never be fetched; the parser
	// refuses it before any request is built.
	for _, url := range []string{"http://169.254.169.254/latest/meta-data", "https://gitlab.com/leanhanc/tero", "file:///etc/passwd"} {
		expectField(t, postDashboard(t, "admin", "/api/repositories/lookup", map[string]string{"url": url}), "repository")
		expectField(t, postDashboard(t, "admin", "/api/apps", map[string]string{"repository": url, "branch": "main", "displayName": "Nope", "name": "nope"}), "repository")
	}
}

func testDefaultBranchSuggested(t *testing.T) {
	response := postDashboard(t, "admin", "/api/repositories/lookup", map[string]string{"url": fixtureRepository + ".git"})
	assertContains(t, response.body, `"repository":"`+fixtureRepository+`"`, `"defaultBranch":"main"`, `"repositoryName":"tero"`)
}

func testCreateRefusals(t *testing.T) {
	expectField(t, createApp(t, "nope", "no-such-branch", ""), "branch")
	expectField(t, postDashboard(t, "admin", "/api/apps", map[string]string{
		"repository": "https://github.com/leanhanc/no-such-repository-for-tero", "branch": "main", "displayName": "Nope", "name": "nope",
	}), "repository")
	for _, folder := range []string{"../", "/etc", "e2e/fixtures/missing"} {
		expectField(t, createApp(t, "nope", "main", folder), "rootDirectory")
	}
}

// testFixtures deploys every fixture and checks each ends where it should.
// The server builds one at a time, in the order they were created.
func testFixtures(t *testing.T) {
	for _, f := range fixtures {
		response := createApp(t, fixtureApp(f.name), "main", "e2e/fixtures/"+f.name)
		if response.status != 201 {
			t.Fatalf("create %s = %d %s", f.name, response.status, response.body)
		}
	}

	for _, f := range fixtures {
		deploy := waitForDeploy(t, fixtureApp(f.name)).Deploys[0]
		if f.answer != "" {
			if deploy.State != "live" {
				t.Errorf("%s ended %s at %q: %s", f.name, deploy.State, deploy.FailedStep, deploy.Reason)
				continue
			}
			// The proxy picks up a newly live release within a second.
			waitUntil(t, 15*time.Second, func() bool {
				return strings.Contains(fetchApp(t, fixtureApp(f.name), "/").output, f.answer)
			})
			assertContains(t, fetchApp(t, fixtureApp(f.name), "/").output, f.answer, "port 8080")
			continue
		}

		if deploy.State != "failed" || deploy.FailedStep != f.failedStep || !strings.Contains(deploy.Reason, f.reason) {
			t.Errorf("%s = %s at %q (%s), want failed at %s with %q", f.name, deploy.State, deploy.FailedStep, deploy.Reason, f.failedStep, f.reason)
		}
	}
}

func testNameRules(t *testing.T) {
	expectField(t, createApp(t, "Not.Valid", "main", ""), "name")
	expectField(t, createApp(t, fixtureApp("npm"), "main", "e2e/fixtures/npm"), "name")
}

func testAppListAndPage(t *testing.T) {
	list := getDashboard(t, "admin", "/api/apps").body
	for _, f := range fixtures {
		assertContains(t, list, `"name":"`+fixtureApp(f.name)+`"`, "https://"+appAddress(fixtureApp(f.name)))
	}

	page := getDashboard(t, "admin", "/api/apps/"+fixtureApp("npm")).body
	assertContains(t, page, `"repository":"`+fixtureRepository+`"`, `"branch":"main"`, `"rootDirectory":"e2e/fixtures/npm"`, `"state":"live"`)
}

func testFailureLogs(t *testing.T) {
	neverListens := getApp(t, fixtureApp("never-listens")).Deploys[0]
	log := getDashboard(t, "admin", fmt.Sprintf("/api/deploys/%d/log", neverListens.ID)).body
	assertContains(t, log, "working, but not listening on PORT", "event: done", `data: "failed"`)

	buildFails := getApp(t, fixtureApp("build-fails")).Deploys[0]
	log = getDashboard(t, "admin", fmt.Sprintf("/api/deploys/%d/log", buildFails.ID)).body
	assertContains(t, log, "this build fails on purpose")
	if strings.Contains(log, "\x1b[") {
		t.Error("the build log still has ANSI escape codes")
	}
}

func testAppAddresses(t *testing.T) {
	app := fixtureApp("npm")
	host := appAddress(app)

	must(t, "curl -sSk https://127.0.0.1:15000/roots/0 -o /tmp/pebble-root.pem")
	trusted := run(t, fmt.Sprintf("curl -sS --cacert /tmp/pebble-root.pem --resolve %s:443:127.0.0.1 https://%s/", host, host))
	assertContains(t, trusted.output, "tero fixture npm")

	redirect := must(t, fmt.Sprintf("curl -sS -o /dev/null -w '%%{http_code} %%{redirect_url}' --resolve %s:80:127.0.0.1 http://%s/path", host, host))
	if redirect != "308 https://"+host+"/path" {
		t.Errorf("HTTP request = %q, want a 308 to HTTPS", redirect)
	}

	apiOnApp := fetchApp(t, app, "/api/state").output
	assertContains(t, apiOnApp, "tero fixture npm")
	if strings.Contains(apiOnApp, "isLoggedIn") {
		t.Error("the dashboard API answered on an app's address")
	}
}

func testNoRouteBeforeLive(t *testing.T) {
	page := run(t, fmt.Sprintf("curl -sS -k -w '\\n%%{http_code}' --resolve %s:443:127.0.0.1 https://%s/", appAddress(fixtureApp("no-start")), appAddress(fixtureApp("no-start"))))
	assertContains(t, page.output, "isn't deployed yet", "503")
}

func liveContainer(t *testing.T, app string) string {
	t.Helper()
	return must(t, asAgent(fmt.Sprintf(`podman ps --filter label=tero.app=%s --format '{{.Names}}'`, app)))
}

func testContainerHardening(t *testing.T) {
	npm := liveContainer(t, fixtureApp("npm"))
	bun := liveContainer(t, fixtureApp("bun"))

	options := must(t, asAgent(`podman inspect --format '{{.HostConfig.CapAdd}} {{.EffectiveCaps}} {{.HostConfig.SecurityOpt}} {{.HostConfig.NetworkMode}} {{.HostConfig.PortBindings}}' `+npm))
	assertContains(t, options, "no-new-privileges", "127.0.0.1")
	if !strings.Contains(options, "pasta") && !strings.Contains(options, "slirp4netns") {
		t.Errorf("container isn't on a network namespace of its own: %s", options)
	}
	if !strings.HasPrefix(options, "[] []") {
		t.Errorf("container has capabilities: %s", options)
	}

	// --userns=auto gives the container a small slice of tero-podman's range, not
	// the whole of it.
	appPID := must(t, asAgent(`podman inspect --format '{{.State.Pid}}' `+npm))
	uidMap := must(t, "sudo cat /proc/"+appPID+"/uid_map")
	if strings.Contains(uidMap, "1000000") {
		t.Errorf("the app's user namespace maps tero-podman's whole range:\n%s", uidMap)
	}

	npmUID := firstHostUID(t, npm)
	bunUID := firstHostUID(t, bun)
	if npmUID == bunUID {
		t.Errorf("two apps share host uid %s", npmUID)
	}
	subUIDStart, _ := strconv.Atoi(must(t, "grep '^tero-podman:' /etc/subuid | cut -d: -f2"))
	for _, uid := range []string{npmUID, bunUID} {
		hostUID, _ := strconv.Atoi(uid)
		if hostUID < subUIDStart || hostUID >= subUIDStart+1_000_000 {
			t.Errorf("app host uid %s is outside tero-podman's subordinate range starting at %d", uid, subUIDStart)
		}
	}

	port := must(t, asAgent(`podman port `+npm+` 8080`))
	if !strings.HasPrefix(port, "127.0.0.1:") {
		t.Errorf("app port is published on %s, want 127.0.0.1 only", port)
	}
}

func firstHostUID(t *testing.T, container string) string {
	t.Helper()
	lines := strings.Split(must(t, asAgent(`podman top `+container+` huser`)), "\n")
	if len(lines) < 2 {
		t.Fatalf("podman top %s printed no processes", container)
	}
	return strings.TrimSpace(lines[1])
}

func testAppsIsolated(t *testing.T) {
	npm := liveContainer(t, fixtureApp("npm"))
	bun := liveContainer(t, fixtureApp("bun"))
	bunPort := strings.TrimPrefix(must(t, asAgent(`podman port `+bun+` 8080`)), "127.0.0.1:")
	vmIP := must(t, "hostname -I | awk '{print $1}'")

	// Every way the npm app could reach the host's loopback, where the bun
	// app's port is published. The Lima gateway is left out: Lima forwards
	// the VM's loopback ports to the Mac, which a real server doesn't do.
	for _, target := range []string{"127.0.0.1", "10.0.2.2", "169.254.1.2", "host.containers.internal", vmIP} {
		script := fmt.Sprintf(`const s=require("net").connect(%s,%q);s.setTimeout(3000);s.on("connect",()=>{console.log("REACHED");process.exit(0)});s.on("timeout",()=>{console.log("BLOCKED");process.exit(0)});s.on("error",()=>{console.log("BLOCKED");process.exit(0)})`, bunPort, target)
		got := must(t, asAgent(fmt.Sprintf(`podman exec %s node -e '%s'`, npm, script)))
		if !strings.Contains(got, "BLOCKED") {
			t.Errorf("one app reached another's port through %s: %s", target, got)
		}
	}
}

func testServiceSandboxUnchanged(t *testing.T) {
	testServiceIdentity(t)
	processes := must(t, "cat /sys/fs/cgroup/system.slice/tero.service/cgroup.procs | wc -l")
	if processes != "1" {
		t.Errorf("the service's cgroup has %s processes, want only the service", processes)
	}
}

func testBuildKitGone(t *testing.T) {
	buildkit := must(t, asAgent(`podman ps --all --filter name=tero-buildkit --format '{{.Names}}'`))
	if buildkit != "" {
		t.Errorf("BuildKit containers left after builds: %s", buildkit)
	}

	images := must(t, asAgent(`podman images --format '{{.Repository}}:{{.Tag}}'`))
	assertContains(t, images, "localhost/tero/"+fixtureApp("npm")+":deploy-")
	if tarballs := run(t, "sudo ls /var/lib/tero-agent/builds").output; strings.Contains(tarballs, ".tar") {
		t.Errorf("image tarballs left behind: %s", tarballs)
	}
}

func testAppProcessExits(t *testing.T) {
	app := fixtureApp("npm")
	must(t, asAgent("podman kill "+liveContainer(t, app)))
	waitUntil(t, time.Minute, func() bool {
		return strings.Contains(fetchApp(t, app, "/").output, "tero fixture npm")
	})
}

// pushToRedeployBranch commits a change to the bun fixture on the e2e-redeploy
// branch of the VM's repository, as a developer pushing to GitHub would.
func pushToRedeployBranch(t *testing.T, indexTS string) {
	t.Helper()
	content := base64.StdEncoding.EncodeToString([]byte(indexTS))
	must(t, fmt.Sprintf(`set -e
		rm -rf /tmp/e2e-push && git clone -q --branch %s %s /tmp/e2e-push
		cd /tmp/e2e-push && echo %s | base64 -d > e2e/fixtures/bun/index.ts
		git -c user.name=tero-e2e -c user.email=e2e@tero.test commit -qam "e2e change"
		git push -q origin %s`, redeployBranch, vmRepository, content, redeployBranch))
}

func bunServer(text string) string {
	return "Bun.serve({ port: Number(process.env.PORT), fetch: () => new Response('" + text + "') });\n"
}

const neverListensBun = "console.log('working, but not listening on PORT');\nsetInterval(() => {}, 1000);\n"

// redeployAndWatch redeploys the app and requests it every second until the
// deploy ends, returning the deploy and how many requests failed.
func redeployAndWatch(t *testing.T, app string) (appDetail, int) {
	t.Helper()

	if response := postDashboard(t, "admin", "/api/apps/"+app+"/deploys", map[string]string{}); response.status != 202 {
		t.Fatalf("redeploy = %d %s", response.status, response.body)
	}

	failedRequests := 0
	var detail appDetail
	deadline := time.Now().Add(deployTimeout)
	for time.Now().Before(deadline) {
		if fetchApp(t, app, "/").exitCode != 0 {
			failedRequests++
		}
		detail = getApp(t, app)
		state := detail.Deploys[0].State
		if state == "live" || state == "failed" {
			return detail, failedRequests
		}
		time.Sleep(time.Second)
	}

	t.Fatalf("%s's redeploy didn't finish", app)
	return detail, failedRequests
}

const redeployApp = "fx-redeploy"

func testRedeployNewCommit(t *testing.T) {
	if response := createApp(t, redeployApp, redeployBranch, "e2e/fixtures/bun"); response.status != 201 {
		t.Fatalf("create = %d %s", response.status, response.body)
	}
	first := waitForDeploy(t, redeployApp).Deploys[0]
	if first.State != "live" {
		t.Fatalf("first deploy = %s: %s", first.State, first.Reason)
	}

	pushToRedeployBranch(t, bunServer("second commit"))
	if response := postDashboard(t, "admin", "/api/apps/"+redeployApp+"/deploys", map[string]string{}); response.status != 202 {
		t.Fatalf("redeploy = %d %s", response.status, response.body)
	}
	// A second Redeploy while the first is queued takes it over instead of
	// adding another.
	second := postDashboard(t, "admin", "/api/apps/"+redeployApp+"/deploys", map[string]string{})
	if second.status != 202 {
		t.Errorf("redeploy while one is queued = %d %s, want 202", second.status, second.body)
	}

	// On a fast server the agent can claim the first Redeploy before the
	// second arrives, so the second queues behind it: three deploys, never
	// more.
	detail := waitForDeploy(t, redeployApp)
	if len(detail.Deploys) != 2 && len(detail.Deploys) != 3 {
		t.Errorf("deploys after two quick redeploys = %d, want 2 or 3", len(detail.Deploys))
	}
	if detail.Deploys[0].State != "live" || detail.Deploys[0].CommitSHA == first.CommitSHA {
		t.Fatalf("redeploy = %s on %s, want live on a new commit", detail.Deploys[0].State, detail.Deploys[0].CommitSHA)
	}
	for _, previous := range detail.Deploys[1:] {
		if previous.State != "superseded" {
			t.Errorf("previous deploy %d = %s, want superseded", previous.ID, previous.State)
		}
	}
	waitUntil(t, 15*time.Second, func() bool {
		return strings.Contains(fetchApp(t, redeployApp, "/").output, "second commit")
	})
}

func testFailedRedeploy(t *testing.T) {
	pushToRedeployBranch(t, neverListensBun)

	detail, failedRequests := redeployAndWatch(t, redeployApp)
	if detail.Deploys[0].State != "failed" || detail.Deploys[0].FailedStep != "starting" {
		t.Fatalf("redeploy = %s at %s, want failed at starting", detail.Deploys[0].State, detail.Deploys[0].FailedStep)
	}
	if failedRequests > 0 {
		t.Errorf("%d requests failed while the redeploy ran", failedRequests)
	}
	assertContains(t, fetchApp(t, redeployApp, "/").output, "second commit")
}

// loadClients is how many request loops run at once against an app, so the
// switch is crossed by requests in flight, not only by requests started after it.
const loadClients = 4

// minLoadRequests is fewer requests than the loops send during any deploy, so
// a load that never ran can't pass as one that saw no failures.
const minLoadRequests = 100

func testRequestsDuringDeploy(t *testing.T) {
	pushToRedeployBranch(t, bunServer("under load"))

	stopLoad := startLoad(t, redeployApp)
	detail, _ := redeployAndWatch(t, redeployApp)
	if detail.Deploys[0].State != "live" {
		stopLoad()
		t.Fatalf("redeploy under load = %s: %s", detail.Deploys[0].State, detail.Deploys[0].Reason)
	}
	// The old release is removed after the proxy switches, so the load keeps
	// running until the new one answers and a little past it.
	waitUntil(t, 15*time.Second, func() bool {
		return strings.Contains(fetchApp(t, redeployApp, "/").output, "under load")
	})
	time.Sleep(10 * time.Second)
	requests := stopLoad()

	if len(requests) < minLoadRequests {
		t.Fatalf("the load sent %d requests during the redeploy, want at least %d", len(requests), minLoadRequests)
	}
	var failed []loadRequest
	for _, request := range requests {
		if request.status != "200" {
			failed = append(failed, request)
		}
	}
	if len(failed) == 0 {
		return
	}

	t.Errorf("%d of %d requests during the redeploy didn't get 200", len(failed), len(requests))
	for _, request := range failed[:min(len(failed), 10)] {
		t.Errorf("started at %s: status %s, curl exit %s", request.startedAt, request.status, request.curlExit)
	}
	first := failed[0].startedAt
	t.Logf("the service and agent around the first failure:\n%s", run(t, fmt.Sprintf(
		"sudo journalctl -u tero -u tero-agent -u tero-podman --since @$((%s - 5)) --until @$((%s + 10)) --no-pager -o short-precise", first, first)).output)
}

// loadRequest is one request the load sent: the second it started, the HTTP
// status (000 when nothing came back) and curl's exit code, which tells a
// refused connection (7) from a reset (56), an empty reply (52) or a timeout (28).
type loadRequest struct {
	startedAt string
	status    string
	curlExit  string
}

// startLoad starts loadClients loops in the VM that request the app's address
// back to back and record each request. The returned function stops them and
// returns every request. curl waits up to 30 seconds, so a request answered
// slowly on a busy server still counts as answered.
func startLoad(t *testing.T, app string) func() []loadRequest {
	t.Helper()
	host := appAddress(app)
	prefix := "/tmp/e2e-load-" + app
	request := fmt.Sprintf(`curl -sk --max-time 30 --resolve %s:443:127.0.0.1 -o /dev/null -w "%%{http_code} %%{exitcode}" https://%s/`, host, host)
	must(t, fmt.Sprintf(`set -e
		rm -f %[1]s.*
		touch %[1]s.run
		for client in $(seq %[2]d); do
			setsid bash -c 'while [ -e %[1]s.run ]; do echo "$(date +%%s) $(%[3]s)" >> %[1]s.$0.requests; done' "$client" >/dev/null 2>&1 </dev/null &
		done`, prefix, loadClients, request))

	return func() []loadRequest {
		t.Helper()
		// The loops finish the request in flight, at most curl's 30-second limit.
		output := must(t, fmt.Sprintf("rm -f %[1]s.run && sleep 31 && cat %[1]s.*.requests", prefix))

		var requests []loadRequest
		for _, line := range strings.Split(output, "\n") {
			fields := strings.Fields(line)
			if len(fields) != 3 {
				continue
			}
			requests = append(requests, loadRequest{startedAt: fields[0], status: fields[1], curlExit: fields[2]})
		}
		return requests
	}
}

func testImageRetention(t *testing.T) {
	for _, outOfRange := range []int{0, 11} {
		response := postDashboard(t, "admin", "/api/server-settings", map[string]int{"releasesKept": outOfRange})
		if response.status != 422 {
			t.Errorf("releasesKept %d = %d %s, want 422", outOfRange, response.status, response.body)
		}
	}
	setReleasesKept(t, 2)
	defer setReleasesKept(t, 3)

	pushToRedeployBranch(t, bunServer("kept images"))
	detail, _ := redeployAndWatch(t, redeployApp)
	if detail.Deploys[0].State != "live" {
		t.Fatalf("redeploy = %s: %s", detail.Deploys[0].State, detail.Deploys[0].Reason)
	}
	// The old release is retired and images pruned after the deploy is live.
	waitUntil(t, time.Minute, func() bool { return len(appImages(t, redeployApp)) == 2 })
	detail = getApp(t, redeployApp)
	if blockers := rollbackBlockers(detail); !slices.Equal(blockers[:2], []string{"live", ""}) || !slices.Contains(blockers, "imageRemoved") {
		t.Errorf("rollback blockers, newest first = %v, want live, then one kept, then some removed", blockers)
	}

	// Lowering the setting removes nothing until the agent next prunes.
	setReleasesKept(t, 1)
	if images := appImages(t, redeployApp); len(images) != 2 {
		t.Errorf("images right after lowering the setting = %v, want 2", images)
	}
	must(t, agentSystemctl+" restart tero-agent")
	waitUntil(t, time.Minute, func() bool { return len(appImages(t, redeployApp)) == 1 })
	waitUntil(t, 15*time.Second, func() bool {
		return strings.Contains(fetchApp(t, redeployApp, "/").output, "kept images")
	})
}

// testRollback deploys two commits, rolls back to the first and redeploys.
func testRollback(t *testing.T) {
	first := deployCommit(t, "rollback one")
	deployCommit(t, "rollback two")

	rollBack(t, redeployApp, first.ID)
	again := postDashboard(t, "admin", fmt.Sprintf("/api/apps/%s/deploys/%d/rollback", redeployApp, first.ID), map[string]string{})
	if again.status != 409 || !strings.Contains(again.body, "in progress") {
		t.Errorf("rollback while one is queued = %d %s, want 409 saying a deploy is in progress", again.status, again.body)
	}

	rollback := waitForDeploy(t, redeployApp).Deploys[0]
	if rollback.State != "live" || rollback.Trigger != "rollback" || rollback.RollbackOf != first.ID || rollback.CommitSHA != first.CommitSHA {
		t.Fatalf("rollback = %s (%s of %d) on %s: %s, want live, a rollback of %d on %s",
			rollback.State, rollback.Trigger, rollback.RollbackOf, rollback.CommitSHA, rollback.Reason, first.ID, first.CommitSHA)
	}
	log := getDashboard(t, "admin", fmt.Sprintf("/api/deploys/%d/log", rollback.ID)).body
	assertContains(t, log, "Rolling back to deploy")
	for _, step := range []string{"Fetching", "Building the image"} {
		if strings.Contains(log, step) {
			t.Errorf("the rollback's log shows %q:\n%s", step, log)
		}
	}
	waitUntil(t, 15*time.Second, func() bool {
		return strings.Contains(fetchApp(t, redeployApp, "/").output, "rollback one")
	})
	container := liveContainer(t, redeployApp)
	env := must(t, asAgent("podman inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "+container))
	mounts := must(t, asAgent("podman inspect --format '{{json .Mounts}}' "+container))
	if !strings.Contains(env, "PORT=") || strings.Contains(mounts, "tero-env") {
		t.Errorf("the rolled back app has environment\n%s\nand mounts %s, want PORT and no variables file", env, mounts)
	}

	detail, _ := redeployAndWatch(t, redeployApp)
	if detail.Deploys[0].State != "live" || detail.Deploys[0].Trigger != "manual" {
		t.Fatalf("redeploy after the rollback = %s (%s)", detail.Deploys[0].State, detail.Deploys[0].Trigger)
	}
	waitUntil(t, 15*time.Second, func() bool {
		return strings.Contains(fetchApp(t, redeployApp, "/").output, "rollback two")
	})
}

// testRollbackTargetRewritten rewrites a rollback's target row as a
// compromised dashboard could, and checks the agent starts nothing.
func testRollbackTargetRewritten(t *testing.T) {
	targets := keptBuilds(getApp(t, redeployApp))
	if len(targets) < 2 {
		t.Fatalf("kept builds to roll back to = %v, want 2", targets)
	}
	otherImage := getApp(t, fixtureApp("npm")).Deploys[0]

	// The release the last redeploy replaced is removed after a drain.
	var containersBefore []string
	waitUntil(t, time.Minute, func() bool {
		containersBefore = appContainers(t, redeployApp)
		return len(containersBefore) == 1
	})
	sqlAsDashboard(t, fmt.Sprintf("UPDATE deploys SET image = (SELECT image FROM deploys WHERE id = %d) WHERE id = %d", otherImage.ID, targets[0]))
	defer sqlAsDashboard(t, fmt.Sprintf("UPDATE deploys SET image = 'localhost/tero/%s:deploy-%d' WHERE id = %d", redeployApp, targets[0], targets[0]))
	rollBack(t, redeployApp, targets[0])
	rollback := waitForDeploy(t, redeployApp).Deploys[0]
	if rollback.State != "failed" || !strings.Contains(rollback.Reason, "isn't an earlier release of this app") {
		t.Errorf("rollback to another app's image = %s: %s, want failed before starting", rollback.State, rollback.Reason)
	}
	if containers := appContainers(t, redeployApp); !slices.Equal(containers, containersBefore) {
		t.Errorf("containers after the refused rollback = %v, want %v", containers, containersBefore)
	}

	// An image of this app built from another folder, as a rewritten
	// database could also name.
	sqlAsDashboard(t, fmt.Sprintf("UPDATE apps SET root_directory = 'e2e/fixtures/npm' WHERE name = '%s'", redeployApp))
	defer sqlAsDashboard(t, fmt.Sprintf("UPDATE apps SET root_directory = 'e2e/fixtures/bun' WHERE name = '%s'", redeployApp))
	rollBack(t, redeployApp, targets[1])
	rollback = waitForDeploy(t, redeployApp).Deploys[0]
	if rollback.State != "failed" || !strings.Contains(rollback.Reason, "another repository, branch or folder") {
		t.Errorf("rollback to an image from another folder = %s: %s, want failed before starting", rollback.State, rollback.Reason)
	}
	assertContains(t, fetchApp(t, redeployApp, "/").output, "rollback two")
}

// keptBuilds returns the deploys the app can roll back to that built their
// own image, named after their id, newest first.
func keptBuilds(detail appDetail) []int64 {
	var builds []int64
	for _, deploy := range detail.Deploys {
		if deploy.RollbackBlocker == "" && deploy.Trigger != "rollback" {
			builds = append(builds, deploy.ID)
		}
	}
	return builds
}

// deployCommit pushes a commit whose app answers text and deploys it.
func deployCommit(t *testing.T, text string) struct {
	ID        int64
	CommitSHA string
} {
	t.Helper()
	pushToRedeployBranch(t, bunServer(text))
	detail, _ := redeployAndWatch(t, redeployApp)
	deploy := detail.Deploys[0]
	if deploy.State != "live" {
		t.Fatalf("deploy of %q = %s: %s", text, deploy.State, deploy.Reason)
	}
	return struct {
		ID        int64
		CommitSHA string
	}{deploy.ID, deploy.CommitSHA}
}

func rollBack(t *testing.T, app string, deployID int64) {
	t.Helper()
	response := postDashboard(t, "admin", fmt.Sprintf("/api/apps/%s/deploys/%d/rollback", app, deployID), map[string]string{})
	if response.status != 202 {
		t.Fatalf("rollback of %s to %d = %d %s", app, deployID, response.status, response.body)
	}
}

// appContainers lists the app's containers in tero-podman's store.
func appContainers(t *testing.T, app string) []string {
	t.Helper()
	output := must(t, asAgent(fmt.Sprintf("podman ps --all --format '{{.Names}}' --filter 'label=tero.app=%s'", app)))
	containers := strings.Fields(output)
	slices.Sort(containers)
	return containers
}

// sqlAsDashboard writes tero.db as the dashboard's user can.
func sqlAsDashboard(t *testing.T, statement string) {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString([]byte(statement))
	must(t, `sudo -u tero python3 -c 'import base64, sqlite3, sys
db = sqlite3.connect("/var/lib/tero-shared/db/tero.db")
db.execute(base64.b64decode(sys.argv[1]).decode())
db.commit()' `+encoded)
}

func setReleasesKept(t *testing.T, count int) {
	t.Helper()
	if response := postDashboard(t, "admin", "/api/server-settings", map[string]int{"releasesKept": count}); response.status != 204 {
		t.Fatalf("releasesKept %d = %d %s", count, response.status, response.body)
	}
}

// appImages lists the app's images in tero-podman's store.
func appImages(t *testing.T, app string) []string {
	t.Helper()
	output := must(t, asAgent(fmt.Sprintf("podman images --format '{{.Repository}}:{{.Tag}}' --filter 'reference=localhost/tero/%s'", app)))
	return strings.Fields(output)
}

// rollbackBlockers returns each successful deploy's rollback blocker, newest
// first.
func rollbackBlockers(detail appDetail) []string {
	var blockers []string
	for _, deploy := range detail.Deploys {
		if deploy.State == "live" || deploy.State == "superseded" {
			blockers = append(blockers, deploy.RollbackBlocker)
		}
	}
	return blockers
}

// testAppRoutesNoRootWork extends slice 1's check to the app routes: the
// service hands deploys to the agent through the database and never starts a
// process itself.
func testAppRoutesNoRootWork(t *testing.T) {
	servicePID := must(t, "systemctl show tero --property=MainPID --value")
	auditRule := "always,exit -F arch=b64 -S execve,execveat -F ppid=" + servicePID + " -k e2e-tero-app-exec"
	must(t, "sudo auditctl -a "+auditRule)
	defer run(t, "sudo auditctl -d "+auditRule)

	app := fixtureApp("npm")
	deployID := getApp(t, app).Deploys[0].ID
	postDashboard(t, "admin", "/api/repositories/lookup", map[string]string{"url": fixtureRepository})
	getDashboard(t, "admin", "/api/apps")
	getDashboard(t, "admin", "/api/apps/"+app)
	getDashboard(t, "admin", fmt.Sprintf("/api/deploys/%d/log", deployID))
	postDashboard(t, "admin", "/api/apps/"+app+"/display-name", map[string]string{"displayName": "Root audit"})
	postDashboard(t, "admin", "/api/apps/"+app+"/settings", map[string]bool{"runTogether": true})
	postDashboard(t, "admin", "/api/apps/"+app+"/deploys", map[string]string{})
	createApp(t, "root-audit", "main", "e2e/fixtures/npm")
	waitForDeploy(t, app)
	waitForDeploy(t, "root-audit")

	spawned := run(t, "sudo ausearch -k e2e-tero-app-exec --raw")
	if strings.Contains(spawned.output, "type=SYSCALL") {
		t.Errorf("the service started processes:\n%s", spawned.output)
	}
}

func testStopFirst(t *testing.T) {
	if response := postDashboard(t, "admin", "/api/apps/"+redeployApp+"/settings", map[string]bool{"runTogether": false}); response.status != 204 {
		t.Fatalf("settings = %d %s", response.status, response.body)
	}

	pushToRedeployBranch(t, bunServer("stopped first"))
	detail, _ := redeployAndWatch(t, redeployApp)
	if detail.Deploys[0].State != "live" {
		t.Fatalf("stop-first redeploy = %s: %s", detail.Deploys[0].State, detail.Deploys[0].Reason)
	}
	log := getDashboard(t, "admin", fmt.Sprintf("/api/deploys/%d/log", detail.Deploys[0].ID)).body
	assertContains(t, log, "Stopping the live release first")
	waitUntil(t, 15*time.Second, func() bool {
		return strings.Contains(fetchApp(t, redeployApp, "/").output, "stopped first")
	})

	pushToRedeployBranch(t, neverListensBun)
	detail, _ = redeployAndWatch(t, redeployApp)
	if detail.Deploys[0].State != "failed" {
		t.Fatalf("failing stop-first redeploy = %s", detail.Deploys[0].State)
	}
	waitUntil(t, time.Minute, func() bool {
		return strings.Contains(fetchApp(t, redeployApp, "/").output, "stopped first")
	})
}

func testInterruptedDeploy(t *testing.T) {
	app := fixtureApp("npm")
	if response := postDashboard(t, "admin", "/api/apps/"+app+"/deploys", map[string]string{}); response.status != 202 {
		t.Fatalf("redeploy = %d %s", response.status, response.body)
	}
	// A cached build can go from building to starting in a few seconds, and
	// both count as half done when the agent starts again.
	waitUntil(t, time.Minute, func() bool {
		state := getApp(t, app).Deploys[0].State
		return state == "building" || state == "starting"
	})

	must(t, agentSystemctl+" restart tero-agent")

	detail := waitForDeploy(t, app)
	if detail.Deploys[0].State != "failed" || !strings.Contains(detail.Deploys[0].Reason, "Tero restarted") {
		t.Errorf("interrupted deploy = %s: %s", detail.Deploys[0].State, detail.Deploys[0].Reason)
	}
	waitUntil(t, time.Minute, func() bool {
		return must(t, asAgent(`podman ps --all --filter name=tero-buildkit --format '{{.Names}}'`)) == ""
	})
	assertContains(t, fetchApp(t, app, "/").output, "tero fixture npm")
}
