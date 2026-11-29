package serve

import (
	"net/http"
	"sync/atomic"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp/reverseproxy"
)

func init() {
	caddy.RegisterModule(appUpstream{})
	caddy.RegisterModule(new(appIsLive))
}

// liveUpstreams maps each app with a live release to the loopback address its
// container listens on. Switching a release only swaps this map: reloading
// Caddy's config drops connections that are mid-handshake, so it is reloaded
// only when apps are added or removed.
var liveUpstreams atomic.Pointer[map[string]string]

// setLiveUpstreams sends each app's new requests to the upstream in routes.
// Requests already proxied finish on the upstream they started on.
func setLiveUpstreams(routes []appRoute) {
	upstreams := make(map[string]string, len(routes))
	for _, route := range routes {
		if route.Upstream != "" {
			upstreams[route.AppName] = route.Upstream
		}
	}
	liveUpstreams.Store(&upstreams)
}

// liveUpstream returns the address of the app's live container.
func liveUpstream(appName string) (string, bool) {
	upstreams := liveUpstreams.Load()
	if upstreams == nil {
		return "", false
	}

	upstream, isLive := (*upstreams)[appName]
	return upstream, isLive
}

// appUpstream is the "tero_app" dynamic upstream source: reverse_proxy asks it
// for the app's live container on every request and on every retry.
type appUpstream struct {
	App string `json:"app"`
}

func (appUpstream) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.reverse_proxy.upstreams.tero_app",
		New: func() caddy.Module { return new(appUpstream) },
	}
}

// GetUpstreams returns no upstream for an app with no live release, which the
// tero_app_live matcher keeps from reaching the proxy.
func (u appUpstream) GetUpstreams(*http.Request) ([]*reverseproxy.Upstream, error) {
	upstream, isLive := liveUpstream(u.App)
	if !isLive {
		return nil, nil
	}

	return []*reverseproxy.Upstream{{Dial: upstream}}, nil
}

// appIsLive is the "tero_app_live" request matcher, whose config is the app's
// name. It matches while the app has a live release.
type appIsLive string

func (*appIsLive) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.matchers.tero_app_live",
		New: func() caddy.Module { return new(appIsLive) },
	}
}

func (m *appIsLive) MatchWithError(*http.Request) (bool, error) {
	_, isLive := liveUpstream(string(*m))
	return isLive, nil
}

var _ reverseproxy.UpstreamSource = appUpstream{}
