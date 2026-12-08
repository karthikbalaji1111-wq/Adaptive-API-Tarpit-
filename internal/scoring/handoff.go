package scoring

// A botnet that rotates through many addresses spreads one crawl across
// them: an address asks for a few ids in order, then another address
// carries on from the next id. Every address on its own looks quiet. But
// joined end to end their runs form one long crawl, which people browsing
// at random almost never do.

const (
	// handoffGap is the longest pause between one run ending and another
	// address carrying on that still counts as the same crawl.
	handoffGap = 30_000 // milliseconds

	// minRunLength is the fewest ids in order that count as a run. People
	// rarely open three neighbouring ids, so a person cannot be joined to
	// a botnet's chain by chance just by landing on the next id once.
	minRunLength = 3

	// maxRuns caps how many runs are kept per client.
	maxRuns = 64
)

// Chain is the hand-off chain a client belongs to. Size counts every
// client in it, this one included. ID names the chain by the smallest
// client id in it, so all members report the same id. A client in no
// chain has Size 1 and no ID.
type Chain struct {
	ID   string
	Size int
}

// Strength turns the chain's size into a feature, from 0 for no chain to
// 1 for ten or more clients.
func (c Chain) Strength() float64 {
	if c.Size < 2 {
		return 0
	}
	return min(float64(c.Size-1)/9, 1)
}

// handoffChains links two clients of the same tenant when a run of one
// starts on the id right after a run of the other ended, within
// handoffGap, and returns the chain each client belongs to.
func handoffChains(clients []Client) []Chain {
	parent := make([]int, len(clients))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}

	type key struct {
		tenant string
		id     int64
	}
	type runEnd struct {
		client int
		ms     int64
	}
	ends := map[key][]runEnd{}
	for i := range clients {
		c := &clients[i]
		for _, r := range c.Runs {
			if r.EndID-r.StartID+1 >= minRunLength {
				k := key{c.TenantID, r.EndID}
				ends[k] = append(ends[k], runEnd{i, r.EndMS})
			}
		}
	}
	for i := range clients {
		c := &clients[i]
		for _, r := range c.Runs {
			if r.StartID <= 1 || r.EndID-r.StartID+1 < minRunLength {
				continue
			}
			for _, e := range ends[key{c.TenantID, r.StartID - 1}] {
				if gap := r.StartMS - e.ms; e.client != i && gap >= 0 && gap <= handoffGap {
					parent[find(i)] = find(e.client)
				}
			}
		}
	}

	size := map[int]int{}
	name := map[int]string{}
	for i := range clients {
		root := find(i)
		size[root]++
		if n, ok := name[root]; !ok || clients[i].ID < n {
			name[root] = clients[i].ID
		}
	}
	out := make([]Chain, len(clients))
	for i := range clients {
		root := find(i)
		out[i] = Chain{Size: size[root]}
		if size[root] > 1 {
			out[i].ID = name[root]
		}
	}
	return out
}
