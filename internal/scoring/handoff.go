package scoring

// A botnet that rotates through many addresses spreads one crawl across
// them: each address asks for a few ids in order, then the next address
// carries on from the next id. Every address on its own looks quiet. But
// joined end to end they form a chain, which people browsing at random
// almost never do.

// handoffGap is the longest pause between one address stopping and the
// next one carrying on that still counts as the same crawl.
const handoffGap = 30_000 // milliseconds

// handoffChains links each client to any client of the same tenant that
// carried on from its last id within handoffGap, and returns for each
// client how long the chain it belongs to is, from 0 for none to 1 for
// ten or more clients.
func handoffChains(clients []Client) []float64 {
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

	type end struct {
		tenant string
		id     int64
	}
	byLast := map[end][]int{}
	for i := range clients {
		if c := &clients[i]; c.LastID > 0 {
			k := end{c.TenantID, c.LastID}
			byLast[k] = append(byLast[k], i)
		}
	}
	for i := range clients {
		c := &clients[i]
		if c.FirstID <= 1 {
			continue
		}
		for _, j := range byLast[end{c.TenantID, c.FirstID - 1}] {
			if j == i {
				continue
			}
			gap := c.FirstMS - clients[j].LastMS
			if gap >= 0 && gap <= handoffGap {
				parent[find(i)] = find(j)
			}
		}
	}

	size := map[int]int{}
	for i := range clients {
		size[find(i)]++
	}
	out := make([]float64, len(clients))
	for i := range clients {
		out[i] = min(float64(size[find(i)]-1)/9, 1)
	}
	return out
}
