package serve

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/caddyserver/caddy/v2"

	"github.com/leanhanc/tero/internal/apps"
)

// routePollInterval is how often the service checks for new apps and newly
// live deploys. The agent writes them to the database; the service switches
// the proxy when they change.
const routePollInterval = time.Second

// notDeployedPage is served on an app's address until its first deploy is
// live, so the address never falls through to the dashboard.
const notDeployedPage = `<!doctype html><meta charset="utf-8"><title>Not deployed yet</title>` +
	`<p>This app isn't deployed yet. If you're its admin, check its deploys in the Tero dashboard.</p>`

// appRoute is one app's address and, once a deploy is live, the loopback
// address its container listens on.
type appRoute struct {
	AppName  string
	Host     string
	HostPort int
	Upstream string
}

// loadAppRoutes returns every app's route, sorted by host so that two loads
// of the same state compare equal.
func loadAppRoutes(ctx context.Context, db *sql.DB, publicIP string) ([]appRoute, error) {
	if publicIP == "" {
		return nil, nil
	}

	rows, err := db.QueryContext(ctx, `
		SELECT apps.name, COALESCE(live.host_port, 0)
		FROM apps LEFT JOIN deploys AS live ON live.app_id = apps.id AND live.state = 'live'
		ORDER BY apps.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var routes []appRoute
	for rows.Next() {
		var name string
		var hostPort int
		if err := rows.Scan(&name, &hostPort); err != nil {
			return nil, err
		}

		route := appRoute{AppName: name, Host: apps.Host(name, publicIP), HostPort: hostPort}
		if hostPort > 0 {
			route.Upstream = "127.0.0.1:" + strconv.Itoa(hostPort)
		}
		routes = append(routes, route)
	}

	return routes, rows.Err()
}

// watchAppRoutes moves each app's traffic to its live release as soon as it
// changes, and reloads Caddy only when apps are added or removed.
func watchAppRoutes(ctx context.Context, db *sql.DB, settings caddySettings, current []appRoute) {
	ticker := time.NewTicker(routePollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		routes, err := loadAppRoutes(ctx, db, settings.PublicIP)
		if err != nil {
			slog.Error("load app routes", "error", err)
			continue
		}
		if slices.Equal(routes, current) {
			continue
		}

		if hasNewHosts(routes, current) {
			if err := loadCaddy(settings, routes); err != nil {
				slog.Error("reload the web server with new app routes", "error", err)
				continue
			}
		}
		setLiveUpstreams(routes)
		current = routes
		if err := recordServedRoutes(ctx, db, routes); err != nil {
			slog.Error("record the served app routes", "error", err)
		}
	}
}

// hasNewHosts reports whether the apps' addresses differ, which Caddy's config
// and certificates depend on. A new live release changes only an upstream.
func hasNewHosts(routes, current []appRoute) bool {
	return !slices.EqualFunc(routes, current, func(route, currentRoute appRoute) bool {
		return route.Host == currentRoute.Host && route.AppName == currentRoute.AppName
	})
}

func loadCaddy(settings caddySettings, routes []appRoute) error {
	caddyConfig, err := buildCaddyConfig(settings, routes)
	if err != nil {
		return err
	}
	if err := caddy.Run(caddyConfig); err != nil {
		return fmt.Errorf("start the web server: %w", err)
	}

	return nil
}

// recordServedRoutes tells the agent which app ports the proxy now sends
// traffic to, replacing what was recorded before.
func recordServedRoutes(ctx context.Context, db *sql.DB, routes []appRoute) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, "DELETE FROM served_routes"); err != nil {
		return err
	}
	for _, route := range routes {
		if route.HostPort == 0 {
			continue
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO served_routes (app_name, host_port) VALUES (?, ?)", route.AppName, route.HostPort)
		if err != nil {
			return err
		}
	}

	return tx.Commit()
}

// appCaddyRoutes proxies an app's host to its live container, or serves the
// not-deployed page while it has none. Which one applies is decided per
// request, so a new release never needs a config reload. A request whose
// upstream refuses the connection, as when its container has just been
// removed, is retried against the current one; nothing was sent, so this is
// safe for any method. App responses get none of the dashboard's headers.
func appCaddyRoutes(route appRoute) []any {
	host := []string{route.Host}
	proxy := map[string]any{
		"handler":           "reverse_proxy",
		"dynamic_upstreams": map[string]any{"source": "tero_app", "app": route.AppName},
		"load_balancing":    map[string]any{"try_duration": "5s", "try_interval": "250ms"},
	}
	notDeployed := map[string]any{
		"handler":     "static_response",
		"status_code": 503,
		"headers":     map[string][]string{"Content-Type": {"text/html; charset=utf-8"}, "Retry-After": {"30"}},
		"body":        notDeployedPage,
	}

	return []any{
		map[string]any{
			"match":    []any{map[string]any{"host": host, "tero_app_live": route.AppName}},
			"handle":   []any{proxy},
			"terminal": true,
		},
		map[string]any{
			"match":    []any{map[string]any{"host": host}},
			"handle":   []any{notDeployed},
			"terminal": true,
		},
	}
}
