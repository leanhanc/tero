package serve

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestBuildCaddyConfig_v5_0_0_3_4_1_ServesOnlyTheDashboardDomainWithHSTS(t *testing.T) {
	cfg, err := buildCaddyConfig(caddySettings{Domain: "dash.example.com", Issuer: map[string]any{"module": "acme"}}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Admin == nil || !cfg.Admin.Disabled {
		t.Fatal("the Caddy admin API must be disabled")
	}

	apps, err := json.Marshal(cfg.AppsRaw)
	if err != nil {
		t.Fatal(err)
	}

	for _, expected := range []string{`"dash.example.com"`, `":443"`, `Strict-Transport-Security`, `max-age=31536000; includeSubDomains`} {
		if !strings.Contains(string(apps), expected) {
			t.Errorf("config is missing %s", expected)
		}
	}
}

func TestBuildCaddyConfigSetsStrictCSP(t *testing.T) {
	cfg, err := buildCaddyConfig(caddySettings{Domain: "dash.example.com", Issuer: map[string]any{"module": "acme"}}, nil)
	if err != nil {
		t.Fatal(err)
	}

	apps, _ := json.Marshal(cfg.AppsRaw)
	if strings.Contains(string(apps), "unsafe-inline") || strings.Contains(string(apps), "unsafe-eval") {
		t.Error("the CSP allows inline or eval'd code")
	}
	for _, expected := range []string{"default-src 'self'", "frame-ancestors 'none'", `"tero_dashboard"`} {
		if !strings.Contains(string(apps), expected) {
			t.Errorf("config is missing %s", expected)
		}
	}
}

// domains: Dashboard API on an app host / No route before live
func TestBuildCaddyConfigRoutesAppsApartFromTheDashboard(t *testing.T) {
	routes := []appRoute{
		{AppName: "api", Host: "api.203.0.113.10.nip.io", Upstream: "127.0.0.1:41000"},
		{AppName: "web", Host: "web.203.0.113.10.nip.io"},
	}
	cfg, err := buildCaddyConfig(caddySettings{Domain: "dash.example.com", Issuer: map[string]any{"module": "acme"}}, routes)
	if err != nil {
		t.Fatal(err)
	}

	var apps struct {
		HTTP struct {
			Servers map[string]struct {
				Routes []struct {
					Match []struct {
						Host        []string
						TeroAppLive string `json:"tero_app_live"`
					} `json:"match"`
					Handle []map[string]any `json:"handle"`
				} `json:"routes"`
			} `json:"servers"`
		} `json:"http"`
	}
	encoded, _ := json.Marshal(cfg.AppsRaw)
	if err := json.Unmarshal(encoded, &apps); err != nil {
		t.Fatal(err)
	}

	handlers := map[string][]string{}
	for _, route := range apps.HTTP.Servers["dashboard"].Routes {
		match := route.Match[0]
		key := match.Host[0]
		if match.TeroAppLive != "" {
			key += " live " + match.TeroAppLive
		}
		for _, handle := range route.Handle {
			handlers[key] = append(handlers[key], handle["handler"].(string))
		}
	}

	for _, app := range []string{"api", "web"} {
		host := app + ".203.0.113.10.nip.io"
		if got := handlers[host+" live "+app]; !slices.Equal(got, []string{"reverse_proxy"}) {
			t.Errorf("%s's live route handlers = %v, want only reverse_proxy", app, got)
		}
		if got := handlers[host]; !slices.Equal(got, []string{"static_response"}) {
			t.Errorf("%s's fallback handlers = %v, want only the not-deployed page", app, got)
		}
	}
	if strings.Contains(string(encoded), "41000") {
		t.Error("the config names an upstream, so a new release would need a reload")
	}
	if !strings.Contains(string(encoded), `"api.203.0.113.10.nip.io","web.203.0.113.10.nip.io"`) {
		t.Error("app hosts are missing from the certificate subjects")
	}
}

// deployments: Requests during a deploy
func TestNewReleaseNeedsNoReload(t *testing.T) {
	current := []appRoute{{AppName: "api", Host: "api.203.0.113.10.nip.io", HostPort: 41000, Upstream: "127.0.0.1:41000"}}
	newRelease := []appRoute{{AppName: "api", Host: "api.203.0.113.10.nip.io", HostPort: 42000, Upstream: "127.0.0.1:42000"}}
	newApp := append(slices.Clone(newRelease), appRoute{AppName: "web", Host: "web.203.0.113.10.nip.io"})

	if hasNewHosts(newRelease, current) {
		t.Error("a new release of the same app asks for a reload")
	}
	if !hasNewHosts(newApp, newRelease) {
		t.Error("a new app doesn't ask for a reload")
	}
}

func TestLiveUpstreamsFollowTheLatestRoutes(t *testing.T) {
	setLiveUpstreams([]appRoute{{AppName: "api", Upstream: "127.0.0.1:41000"}, {AppName: "web"}})
	t.Cleanup(func() { setLiveUpstreams(nil) })

	isLive := appIsLive("web")
	if matched, _ := isLive.MatchWithError(nil); matched {
		t.Error("an app with no live release matches tero_app_live")
	}
	upstreams, err := appUpstream{App: "api"}.GetUpstreams(nil)
	if err != nil || len(upstreams) != 1 || upstreams[0].Dial != "127.0.0.1:41000" {
		t.Fatalf("api's upstreams = %v, %v", upstreams, err)
	}

	setLiveUpstreams([]appRoute{{AppName: "api", Upstream: "127.0.0.1:42000"}, {AppName: "web", Upstream: "127.0.0.1:43000"}})
	upstreams, _ = appUpstream{App: "api"}.GetUpstreams(nil)
	if upstreams[0].Dial != "127.0.0.1:42000" {
		t.Errorf("api's upstream after the switch = %s", upstreams[0].Dial)
	}
	if matched, _ := isLive.MatchWithError(nil); !matched {
		t.Error("web doesn't match tero_app_live once live")
	}
}
