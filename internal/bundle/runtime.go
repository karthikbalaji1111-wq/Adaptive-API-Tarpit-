package bundle

import (
	"net"
	"net/url"
	"strings"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// Route is a compiled tenant: everything the proxy needs at request time.
type Route struct {
	TenantID string
	Upstream *url.URL
	Engine   *policy.Engine
}

// Runtime is a compiled bundle. It is read only once built, so any number
// of requests can use it at once without locks.
type Runtime struct {
	version  int64
	byHost   map[string]*Route
	fallback *Route
	tenants  int
}

// Compile checks the bundle and builds a Runtime from it.
func Compile(b *Bundle) (*Runtime, error) {
	if err := b.Validate(); err != nil {
		return nil, err
	}
	rt := &Runtime{version: b.Version, byHost: map[string]*Route{}}
	for i := range b.Tenants {
		t := &b.Tenants[i]
		if t.Disabled {
			continue
		}
		engine, err := policy.Compile(&t.Policy)
		if err != nil {
			return nil, err
		}
		u, _ := url.Parse(t.Upstream) // checked by Validate
		r := &Route{TenantID: t.ID, Upstream: u, Engine: engine}
		for _, h := range t.Hosts {
			if h == Wildcard {
				rt.fallback = r
			} else {
				rt.byHost[h] = r
			}
		}
		rt.tenants++
	}
	return rt, nil
}

// Empty returns a runtime with no tenants, used before the first bundle.
func Empty() *Runtime { return &Runtime{byHost: map[string]*Route{}} }

// Version reports the bundle version this runtime came from.
func (rt *Runtime) Version() int64 { return rt.version }

// Tenants reports how many tenants are being served.
func (rt *Runtime) Tenants() int { return rt.tenants }

// Lookup finds the tenant for a request's Host header. The port is ignored
// unless a tenant registered the host with that exact port.
func (rt *Runtime) Lookup(host string) (*Route, bool) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if r, ok := rt.byHost[host]; ok {
		return r, true
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		if r, ok := rt.byHost[strings.TrimSuffix(h, ".")]; ok {
			return r, true
		}
	}
	if rt.fallback != nil {
		return rt.fallback, true
	}
	return nil, false
}
