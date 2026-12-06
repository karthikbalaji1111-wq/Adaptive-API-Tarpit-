package bundle

import (
	"strings"
	"testing"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

func tenant(id string, hosts ...string) Tenant {
	return Tenant{ID: id, Name: id, Hosts: hosts, Upstream: "http://" + id + ".internal:8000", Policy: policy.Policy{Rules: []policy.Rule{}}}
}

func TestLookup(t *testing.T) {
	rt, err := Compile(&Bundle{Version: 4, Tenants: []Tenant{
		tenant("shop", "api.shop.example", "shop.example:8443"),
		tenant("news", "news.example"),
		tenant("catchall", Wildcard),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if rt.Version() != 4 || rt.Tenants() != 3 {
		t.Fatalf("version %d tenants %d", rt.Version(), rt.Tenants())
	}

	tests := map[string]string{
		"api.shop.example":     "shop",
		"API.Shop.Example":     "shop",
		"api.shop.example:443": "shop",
		"api.shop.example.":    "shop",
		"shop.example:8443":    "shop",
		"shop.example:9999":    "catchall",
		"news.example":         "news",
		"unknown.example":      "catchall",
		"[2001:db8::1]:8080":   "catchall",
		"":                     "catchall",
	}
	for host, want := range tests {
		r, ok := rt.Lookup(host)
		if !ok || r.TenantID != want {
			t.Errorf("Lookup(%q) = %v, want %s", host, r, want)
		}
	}
}

func TestLookupWithoutFallback(t *testing.T) {
	rt, err := Compile(&Bundle{Tenants: []Tenant{tenant("shop", "api.shop.example")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rt.Lookup("other.example"); ok {
		t.Fatal("unclaimed host must not match")
	}
	if _, ok := Empty().Lookup("x"); ok {
		t.Fatal("empty runtime must not match")
	}
}

func TestDisabledTenantsAreSkipped(t *testing.T) {
	off := tenant("old", "api.shop.example")
	off.Disabled = true
	// A disabled tenant may keep a host that a live one now uses.
	rt, err := Compile(&Bundle{Tenants: []Tenant{off, tenant("shop", "api.shop.example")}})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := rt.Lookup("api.shop.example"); r.TenantID != "shop" || rt.Tenants() != 1 {
		t.Fatalf("got %v with %d tenants", r, rt.Tenants())
	}
}

func TestValidate(t *testing.T) {
	bad := tenant("x", "Bad Host")
	bad.Upstream = "ftp://nope"
	bad.Name = ""
	bad.Policy.Rules = []policy.Rule{{ID: "r", Action: "explode"}}

	tests := []struct {
		name string
		b    Bundle
		want []string
	}{
		{"bad tenant", Bundle{Tenants: []Tenant{bad}}, []string{"id must be", "name must be", "Bad Host", "upstream", "unknown action"}},
		{"no hosts", Bundle{Tenants: []Tenant{tenant("shop")}}, []string{"at least one host"}},
		{"duplicate id", Bundle{Tenants: []Tenant{tenant("shop", "a.example"), tenant("shop", "b.example")}}, []string{"appears twice"}},
		{"shared host", Bundle{Tenants: []Tenant{tenant("shop", "a.example"), tenant("news", "a.example")}}, []string{"claimed by both"}},
		{"two wildcards", Bundle{Tenants: []Tenant{tenant("shop", "*"), tenant("news", "*")}}, []string{"claimed by both"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.b.Validate()
			if err == nil {
				t.Fatal("expected an error")
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q is missing %q", err, w)
				}
			}
		})
	}
}

func TestValidTenantID(t *testing.T) {
	for _, id := range []string{"shop", "acme-corp", "a1b"} {
		if !ValidTenantID(id) {
			t.Errorf("%q should be valid", id)
		}
	}
	for _, id := range []string{"ab", "-shop", "shop-", "Shop", "shop_1", strings.Repeat("a", 41)} {
		if ValidTenantID(id) {
			t.Errorf("%q should be invalid", id)
		}
	}
}

func TestSingle(t *testing.T) {
	b := Single(&policy.Policy{Version: 9, Rules: []policy.Rule{}}, "http://api:8000")
	rt, err := Compile(b)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := rt.Lookup("anything"); !ok || r.TenantID != "default" || rt.Version() != 9 {
		t.Fatalf("got %v", r)
	}
}
