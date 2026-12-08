package deception

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

var secret = []byte("0123456789abcdef0123456789abcdef")

const catalog = `{"page":1,"total":3,"items":[
 {"id":1,"name":"phone","price":129.18,"stock":31,"category_id":7,"on_sale":true},
 {"id":2,"name":"laptop","price":999.00,"stock":0,"category_id":7,"on_sale":false},
 {"id":3,"name":"camera","price":45.5,"stock":12,"category_id":9,"on_sale":false}
]}`

type product struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	Price      float64 `json:"price"`
	Stock      int     `json:"stock"`
	CategoryID int     `json:"category_id"`
	OnSale     bool    `json:"on_sale"`
}

type page struct {
	Page  int       `json:"page"`
	Total int       `json:"total"`
	Items []product `json:"items"`
}

func mustMutator(t *testing.T) *Mutator {
	t.Helper()
	m, err := NewMutator(secret)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func decode(t *testing.T, b []byte) page {
	t.Helper()
	var p page
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatalf("fake body does not parse into the real type: %v\n%s", err, b)
	}
	return p
}

func TestMutateKeepsShapeAndChangesValues(t *testing.T) {
	m := mustMutator(t)
	res, err := m.Mutate([]byte(catalog), "client-a", "/api/products")
	if err != nil {
		t.Fatal(err)
	}
	orig := decode(t, []byte(catalog))
	fake := decode(t, res.Body)

	if fake.Page != 1 || fake.Total != 3 {
		t.Fatalf("paging fields must not change: %+v", fake)
	}
	if len(fake.Items) != 4 || len(res.Canaries) != 1 {
		t.Fatalf("expected one canary record, got %d items and %v", len(fake.Items), res.Canaries)
	}

	changed := 0
	for _, f := range fake.Items {
		if f.ID == m.Canary("client-a") {
			continue
		}
		o := orig.Items[f.ID-1]
		if f.Name != o.Name || f.CategoryID != o.CategoryID || f.OnSale != o.OnSale {
			t.Errorf("text, ids and flags must not change: %+v vs %+v", f, o)
		}
		if o.Price > 0 && (f.Price < o.Price*0.84 || f.Price > o.Price*1.16) {
			t.Errorf("price moved too far: %v -> %v", o.Price, f.Price)
		}
		if o.Stock == 0 && f.Stock != 0 {
			t.Errorf("zero must stay zero")
		}
		if f.Price != o.Price || f.Stock != o.Stock {
			changed++
		}
	}
	if changed == 0 {
		t.Fatal("nothing was changed")
	}
	if strings.Contains(string(res.Body), "129.180") {
		t.Fatal("decimal places should be kept")
	}
}

func TestMutateIsStablePerClient(t *testing.T) {
	m := mustMutator(t)
	a1, _ := m.Mutate([]byte(catalog), "client-a", "/r")
	a2, _ := m.Mutate([]byte(catalog), "client-a", "/r")
	b, _ := m.Mutate([]byte(catalog), "client-b", "/r")
	if string(a1.Body) != string(a2.Body) {
		t.Fatal("same client must always see the same fake data")
	}
	if string(a1.Body) == string(b.Body) {
		t.Fatal("different clients should see different fake data")
	}
	if a1.Canaries[0] == b.Canaries[0] {
		t.Fatal("canaries must differ per client")
	}
}

func TestCanaryLooksLikeAnID(t *testing.T) {
	m := mustMutator(t)
	c := m.Canary("anyone")
	if c < 100_000_000 || c > 999_999_999 {
		t.Fatalf("canary %d is not nine digits", c)
	}
}

func TestStringIDsGetMatchingCanaries(t *testing.T) {
	m := mustMutator(t)
	body := `[{"uuid":"6f1c2b9e-1a2b-4c3d-8e9f-0a1b2c3d4e5f","n":5}]`
	res, err := m.Mutate([]byte(body), "c", "/x")
	if err != nil || len(res.Canaries) != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if !looksLikeUUID(res.Canaries[0]) {
		t.Fatalf("canary %q should look like a uuid", res.Canaries[0])
	}
}

func TestNoCanaryWithoutIDs(t *testing.T) {
	m := mustMutator(t)
	res, err := m.Mutate([]byte(`{"values":[1,2,3],"rows":[{"a":1}]}`), "c", "/x")
	if err != nil || len(res.Canaries) != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestMutateRejectsNonJSON(t *testing.T) {
	m := mustMutator(t)
	for _, body := range []string{"<html>", `{"a":1}{"b":2}`, ""} {
		if _, err := m.Mutate([]byte(body), "c", "/x"); err == nil {
			t.Errorf("%q should fail", body)
		}
	}
}

func TestNewMutatorNeedsLongSecret(t *testing.T) {
	if _, err := NewMutator([]byte("short")); err == nil {
		t.Fatal("expected an error")
	}
}

func TestIsIdentifier(t *testing.T) {
	for _, k := range []string{"id", "ID", "uuid", "user_id", "productId", "trace-id"} {
		if !isIdentifier(k) {
			t.Errorf("%q should be an id", k)
		}
	}
	for _, k := range []string{"paid", "valid", "price", "Id2"} {
		if isIdentifier(k) {
			t.Errorf("%q should not be an id", k)
		}
	}
}

func registryContract(t *testing.T, r Registry) {
	ctx := context.Background()
	first := Sighting{Token: "123", ClientID: "a", IP: "1.2.3.4", Route: "/p", FirstSeen: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	if err := r.Record(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := r.Record(ctx, Sighting{Token: "123", ClientID: "b"}); err != nil {
		t.Fatal(err)
	}
	got, err := r.Lookup(ctx, "123")
	if err != nil || got.ClientID != "a" || got.IP != "1.2.3.4" || !got.FirstSeen.Equal(first.FirstSeen) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := r.Lookup(ctx, "nope"); !errors.Is(err, ErrUnknownCanary) {
		t.Fatalf("err = %v", err)
	}
}

func TestMemoryRegistry(t *testing.T) { registryContract(t, NewMemoryRegistry()) }

func TestRedisRegistry(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	registryContract(t, NewRedisRegistry(client, "t:"))
	if ttl := mr.TTL("t:canary:123"); ttl != canaryTTL {
		t.Fatalf("ttl = %v", ttl)
	}
}

func BenchmarkMutate(b *testing.B) {
	m, _ := NewMutator(secret)
	body := []byte(catalog)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = m.Mutate(body, "client", "/api/products")
	}
}

func TestEveryCanaryLooksLikeOne(t *testing.T) {
	m, err := NewMutator([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	bodies := []string{
		`[{"id": 1, "price": 5}, {"id": 2, "price": 6}]`,
		`[{"id": "a1b2c3d4e5f6a7b8", "n": 1}]`,
		`[{"id": "3f2504e0-4f89-41d3-9a0c-0305e82c3301", "n": 1}]`,
		`{"items": [{"_id": "0123abcd", "n": 2}]}`,
		`[{"id": "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "n": 1}]`,
	}
	for i := range 200 {
		for _, b := range bodies {
			res, err := m.Mutate([]byte(b), fmt.Sprintf("client-%d", i), "/items")
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Canaries) != 1 {
				t.Fatalf("%s: canaries %v", b, res.Canaries)
			}
			if c := res.Canaries[0]; !LooksLikeCanary(c) {
				t.Fatalf("canary %q from %s does not look like one", c, b)
			}
		}
	}
	for _, s := range []string{"", "1234567", "products", "ABCDEF12", "3f2504e0-4f89-31d3-9a0c-0305e82c3301", "12345678g"} {
		if LooksLikeCanary(s) {
			t.Errorf("%q should not look like a canary", s)
		}
	}
}
