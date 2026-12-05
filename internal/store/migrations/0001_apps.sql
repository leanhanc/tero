-- Apps the admin created. The name is the first label of the app's address,
-- so it never changes; the display name is what the dashboard shows, and can
-- change at any time.
CREATE TABLE apps (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	name           TEXT    NOT NULL UNIQUE,
	display_name   TEXT    NOT NULL DEFAULT '',
	repository     TEXT    NOT NULL,
	branch         TEXT    NOT NULL,
	root_directory TEXT    NOT NULL DEFAULT '',
	-- When off, the old release stops before the new one starts.
	run_together   INTEGER NOT NULL DEFAULT 1 CHECK (run_together IN (0, 1)),
	-- When off, pushes and polls queue nothing; Redeploy still does.
	deploy_on_push INTEGER NOT NULL DEFAULT 1 CHECK (deploy_on_push IN (0, 1)),
	-- GitHub's id for the repository, 0 until the App's installation covers
	-- it. Pushes are matched by it, so a rename keeps working.
	github_repository_id INTEGER NOT NULL DEFAULT 0,
	-- GitHub's id for the repository the first deploy fetched, 0 before it.
	-- A repository that later takes over the URL, after a deletion or a
	-- rename, has another id, and the agent refuses to deploy it.
	pinned_repository_id INTEGER NOT NULL DEFAULT 0,
	-- Failed polls in a row; polling stops at 3 and poll_error says why.
	poll_failures  INTEGER NOT NULL DEFAULT 0,
	poll_error     TEXT    NOT NULL DEFAULT '',
	-- Whether the app has variables in the key service. It only decides whether
	-- the agent asks for them, and the key service decides what it answers, so
	-- nothing is gained by changing it.
	has_variables  INTEGER NOT NULL DEFAULT 0 CHECK (has_variables IN (0, 1)),
	-- Why the agent can't start the live release, while it keeps trying.
	start_problem  TEXT    NOT NULL DEFAULT '',
	created_at     INTEGER NOT NULL
);

-- One row per deploy. The service and the agent queue them, and the agent
-- moves them through the other states; failed_step and reason are set on
-- failure. trigger_type says what queued it, with the pusher's login and the
-- pushed commit for a push. The agent always builds the branch head, so
-- requested_sha is only shown, never built. needs_build is 0 for a deploy that
-- restarts the live image with new values. pending_through is the newest
-- pending change this deploy applies, recorded when it is claimed.
CREATE TABLE deploys (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	app_id         INTEGER NOT NULL REFERENCES apps (id),
	state          TEXT    NOT NULL DEFAULT 'queued'
		CHECK (state IN ('queued', 'building', 'starting', 'live', 'failed', 'superseded')),
	failed_step    TEXT    NOT NULL DEFAULT '',
	reason         TEXT    NOT NULL DEFAULT '',
	commit_sha     TEXT    NOT NULL DEFAULT '',
	commit_message TEXT    NOT NULL DEFAULT '',
	trigger_type   TEXT    NOT NULL DEFAULT 'manual'
		CHECK (trigger_type IN ('create', 'manual', 'push', 'poll', 'variables', 'rollback')),
	-- The deploy a rollback starts the image of, or 0.
	rollback_of    INTEGER NOT NULL DEFAULT 0 CHECK (rollback_of >= 0),
	needs_build    INTEGER NOT NULL DEFAULT 1 CHECK (needs_build IN (0, 1)),
	pending_through INTEGER NOT NULL DEFAULT 0,
	pushed_by      TEXT    NOT NULL DEFAULT '',
	requested_sha  TEXT    NOT NULL DEFAULT '',
	image          TEXT    NOT NULL DEFAULT '',
	-- Whether the image is still in Podman's store, so the deploy can be rolled
	-- back to. The agent clears it when it removes the image.
	image_kept     INTEGER NOT NULL DEFAULT 0 CHECK (image_kept IN (0, 1)),
	container      TEXT    NOT NULL DEFAULT '',
	host_port      INTEGER NOT NULL DEFAULT 0,
	queued_at      INTEGER NOT NULL,
	started_at     INTEGER NOT NULL DEFAULT 0,
	finished_at    INTEGER NOT NULL DEFAULT 0
);

-- An app has at most one live deploy, one running and one queued.
CREATE UNIQUE INDEX deploys_one_live ON deploys (app_id) WHERE state = 'live';
CREATE UNIQUE INDEX deploys_one_running ON deploys (app_id)
	WHERE state IN ('building', 'starting');
CREATE UNIQUE INDEX deploys_one_queued ON deploys (app_id) WHERE state = 'queued';

CREATE INDEX deploys_by_app ON deploys (app_id, id);
CREATE INDEX deploys_by_image ON deploys (image);
CREATE INDEX deploys_by_state ON deploys (state, id);

-- Changes saved since the app's last live deploy, by name: the notice on the
-- dashboard, and whether redeploying them needs a build. A change again gets a
-- newer id, so a deploy that started before it doesn't clear it.
CREATE TABLE app_pending_changes (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	app_id        INTEGER NOT NULL REFERENCES apps (id),
	name          TEXT    NOT NULL,
	touches_build INTEGER NOT NULL CHECK (touches_build IN (0, 1)),
	UNIQUE (app_id, name)
);

-- The GitHub App's installation as the agent last read it from GitHub. A
-- private App has at most one. The App's secrets are in the key service.
CREATE TABLE github_installation (
	id              INTEGER PRIMARY KEY CHECK (id = 1),
	installation_id INTEGER NOT NULL,
	account         TEXT    NOT NULL,
	is_organization INTEGER NOT NULL CHECK (is_organization IN (0, 1)),
	is_suspended    INTEGER NOT NULL CHECK (is_suspended IN (0, 1)),
	refreshed_at    INTEGER NOT NULL
);

-- The repositories the installation covers, by GitHub's id.
CREATE TABLE github_repositories (
	id             INTEGER PRIMARY KEY,
	owner          TEXT    NOT NULL,
	name           TEXT    NOT NULL,
	is_private     INTEGER NOT NULL CHECK (is_private IN (0, 1)),
	default_branch TEXT    NOT NULL
);

-- Work the dashboard asks of the agent, which alone talks to GitHub with the
-- App's credentials. The agent answers each with done or failed and a
-- result; answered requests are pruned after an hour.
CREATE TABLE github_requests (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	kind          TEXT    NOT NULL CHECK (kind IN ('connect', 'refresh_installation', 'check_source')),
	code          TEXT    NOT NULL DEFAULT '',
	state         TEXT    NOT NULL DEFAULT '',
	repository_id INTEGER NOT NULL DEFAULT 0,
	branch        TEXT    NOT NULL DEFAULT '',
	root_directory TEXT   NOT NULL DEFAULT '',
	status        TEXT    NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'done', 'failed')),
	result        TEXT    NOT NULL DEFAULT '',
	created_at    INTEGER NOT NULL,
	answered_at   INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX github_requests_pending ON github_requests (status, id);

-- Webhook deliveries Tero handled, kept for GitHub's 3-day redelivery
-- window: a repeat is ignored, and the agent doesn't ask GitHub to redeliver
-- one Tero already handled.
CREATE TABLE webhook_deliveries (
	guid       TEXT    PRIMARY KEY,
	handled_at INTEGER NOT NULL
);

-- Settings for the whole server, in one row. releases_kept is how many of each
-- app's newest successful releases keep their image for rollback. The agent
-- checks the range again, since the dashboard can write this table.
CREATE TABLE server_settings (
	id            INTEGER PRIMARY KEY CHECK (id = 1),
	releases_kept INTEGER NOT NULL DEFAULT 3 CHECK (releases_kept BETWEEN 1 AND 10)
);
INSERT INTO server_settings (id) VALUES (1);
