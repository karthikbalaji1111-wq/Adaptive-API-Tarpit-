package scoring

import (
	"fmt"
	"testing"
)

// run is a short way to write a Run in tests.
func run(start, end, startMS, endMS int64) Run {
	return Run{StartID: start, EndID: end, StartMS: startMS, EndMS: endMS}
}

func TestHandoffChains(t *testing.T) {
	var clients []Client
	// A botnet: six addresses taking turns. Each turn is a run of five ids
	// in order, handed on to a random-looking next address half a second
	// later, and every address comes back for a second turn. Its first id
	// and last id never line up with anyone, only its runs do.
	bots := 6
	for i := range bots {
		clients = append(clients, Client{TenantID: "shop", ID: fmt.Sprintf("bot%d", i)})
	}
	for turn := range 2 * bots {
		b := (turn * 5) % bots // 0, 5, 4, 3, 2, 1, 0...
		first := int64(turn*5 + 1)
		ms := int64(turn) * 3000
		clients[b].Runs = append(clients[b].Runs, run(first, first+4, ms, ms+2500))
	}
	clients = append(clients,
		// A person who lands on the id right after a bot's run, at the
		// right moment, but opens only that one id: no run, no link.
		Client{TenantID: "shop", ID: "person"},
		// A run that carries on from a bot, but long after.
		Client{TenantID: "shop", ID: "late", Runs: []Run{run(6, 9, 120_000, 121_000)}},
		// The right run at the right moment, on another tenant.
		Client{TenantID: "news", ID: "other", Runs: []Run{run(6, 9, 3000, 4000)}},
		// A run too short to count, even though it lines up.
		Client{TenantID: "shop", ID: "short", Runs: []Run{run(11, 12, 6000, 6500)}},
	)

	got := handoffChains(clients)
	for i := range bots {
		if got[i] != (Chain{ID: "bot0", Size: bots}) {
			t.Fatalf("bot%d chain = %+v, want bot0 with six members", i, got[i])
		}
		if want := float64(bots-1) / 9; got[i].Strength() != want {
			t.Fatalf("bot%d strength = %v, want %v", i, got[i].Strength(), want)
		}
	}
	for i, id := range []string{"person", "late", "other", "short"} {
		if c := got[bots+i]; c != (Chain{Size: 1}) || c.Strength() != 0 {
			t.Fatalf("%s chain = %+v, want none", id, c)
		}
	}
}

func TestLongChainsSaturate(t *testing.T) {
	var clients []Client
	for i := range 12 {
		first := int64(i*5 + 1)
		ms := int64(i) * 3000
		clients = append(clients, Client{TenantID: "shop", ID: fmt.Sprintf("bot%d", i), Runs: []Run{run(first, first+4, ms, ms+2500)}})
	}
	for i, c := range handoffChains(clients) {
		if c.Strength() != 1 || c.Size != 12 {
			t.Fatalf("bot%d chain = %+v, want full strength for a chain of twelve", i, c)
		}
	}
}

func TestShortChainsScoreLow(t *testing.T) {
	two := []Client{
		{TenantID: "shop", ID: "a", Runs: []Run{run(10, 20, 0, 1000)}},
		{TenantID: "shop", ID: "b", Runs: []Run{run(21, 30, 2000, 3000)}},
	}
	got := handoffChains(two)
	if got[0] != got[1] || got[0].ID != "a" || got[0].Strength() > 0.12 {
		t.Fatalf("a chance pair should barely count, got %+v", got)
	}
}
