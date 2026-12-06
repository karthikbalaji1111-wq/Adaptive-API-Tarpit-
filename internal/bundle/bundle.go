// Package bundle describes everything a proxy needs to serve every tenant.
//
// One proxy fleet can protect many APIs at once. Each API is a tenant with
// its own host names, its own upstream, and its own policy. The control
// plane hands proxies a single versioned bundle holding all of them, so a
// proxy is always on one consistent snapshot and never has half of an
// update.
package bundle

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// Tenant is one protected API.
type Tenant struct {
	ID   string `json:"id"`
	Name string `json:"name"`

	// Hosts are the host names this tenant answers on, for example
	// "api.shop.example". A single "*" makes the tenant the catch-all for
	// hosts no other tenant claims.
	Hosts []string `json:"hosts"`

	// Upstream is where allowed requests are forwarded.
	Upstream string `json:"upstream"`

	// Disabled tenants are not served at all.
	Disabled bool `json:"disabled,omitempty"`

	Policy policy.Policy `json:"policy"`
}

// Bundle is every tenant at one point in time.
type Bundle struct {
	// Version goes up whenever any tenant or policy changes.
	Version int64    `json:"version"`
	Tenants []Tenant `json:"tenants"`
}

// Wildcard is the host that matches anything not claimed by another tenant.
const Wildcard = "*"

var (
	tenantIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$`)
	hostPattern     = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(:[0-9]{1,5})?$`)
)

// ValidTenantID reports whether id can be used as a tenant id. Ids end up
// in Redis keys and URLs, so they are kept short and plain.
func ValidTenantID(id string) bool { return tenantIDPattern.MatchString(id) }

// Validate checks a tenant on its own.
func (t *Tenant) Validate() error {
	var errs []error
	if !ValidTenantID(t.ID) {
		errs = append(errs, errors.New("id must be 3 to 40 lowercase letters, digits or '-'"))
	}
	if strings.TrimSpace(t.Name) == "" || len(t.Name) > 100 {
		errs = append(errs, errors.New("name must be 1 to 100 characters"))
	}
	if len(t.Hosts) == 0 {
		errs = append(errs, errors.New("at least one host is required"))
	}
	for _, h := range t.Hosts {
		if h != Wildcard && !hostPattern.MatchString(h) {
			errs = append(errs, fmt.Errorf("host %q is not a valid lowercase host name", h))
		}
	}
	u, err := url.Parse(t.Upstream)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, errors.New("upstream must be an http or https URL"))
	}
	if err := t.Policy.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("policy: %w", err))
	}
	return errors.Join(errs...)
}

// Validate checks every tenant and makes sure no host is claimed twice.
func (b *Bundle) Validate() error {
	var errs []error
	ids := map[string]bool{}
	hosts := map[string]string{}
	for i := range b.Tenants {
		t := &b.Tenants[i]
		if err := t.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("tenant %q: %w", t.ID, err))
		}
		if ids[t.ID] {
			errs = append(errs, fmt.Errorf("tenant %q appears twice", t.ID))
		}
		ids[t.ID] = true
		if t.Disabled {
			continue
		}
		for _, h := range t.Hosts {
			if other, taken := hosts[h]; taken {
				errs = append(errs, fmt.Errorf("host %q is claimed by both %q and %q", h, other, t.ID))
			}
			hosts[h] = t.ID
		}
	}
	return errors.Join(errs...)
}

// Single wraps one policy and upstream as a one tenant bundle that answers
// on every host. It is how a proxy runs on its own, without a control plane.
func Single(p *policy.Policy, upstream string) *Bundle {
	return &Bundle{
		Version: p.Version,
		Tenants: []Tenant{{
			ID:       "default",
			Name:     "Default",
			Hosts:    []string{Wildcard},
			Upstream: upstream,
			Policy:   *p,
		}},
	}
}
