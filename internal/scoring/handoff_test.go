package scoring

import (
	"fmt"
	"testing"
)

func TestHandoffChains(t *testing.T) {
	var clients []Client
	// A botnet: twelve addresses, each asking for five ids in order and
	// handing on to the next address half a second later.
	for i := range 12 {
		first := int64(i*5 + 1)
		clients = append(clients, Client{
			TenantID: "shop", ID: fmt.Sprintf("bot%d", i),
			FirstID: first, LastID: first + 4,
			FirstMS: int64(i) * 3000, LastMS: int64(i)*3000 + 2500,
		})
	}
	// A person who happens to start on the id after a bot's last one, but
	// much later, and one on another tenant at the right moment.
	clients = append(clients,
		Client{TenantID: "shop", ID: "late", FirstID: 6, LastID: 90, FirstMS: 120_000, LastMS: 130_000},
		Client{TenantID: "news", ID: "other", FirstID: 6, LastID: 90, FirstMS: 3000, LastMS: 9000},
		Client{TenantID: "shop", ID: "lists-only"},
	)

	got := handoffChains(clients)
	for i := range 12 {
		if got[i] != 1 {
			t.Fatalf("bot%d chain = %v, want 1 for a chain of twelve", i, got[i])
		}
	}
	for i, id := range []string{"late", "other", "lists-only"} {
		if v := got[12+i]; v != 0 {
			t.Fatalf("%s chain = %v, want 0", id, v)
		}
	}
}

func TestShortChainsScoreLow(t *testing.T) {
	two := []Client{
		{TenantID: "shop", ID: "a", FirstID: 10, LastID: 20, FirstMS: 0, LastMS: 1000},
		{TenantID: "shop", ID: "b", FirstID: 21, LastID: 30, FirstMS: 2000, LastMS: 3000},
	}
	got := handoffChains(two)
	if got[0] != got[1] || got[0] > 0.12 {
		t.Fatalf("a chance pair should barely count, got %v", got)
	}
}
