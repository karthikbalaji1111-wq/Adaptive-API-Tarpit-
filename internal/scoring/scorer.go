package scoring

import "math"

// Result is the score for one client.
type Result struct {
	TenantID string
	ClientID string
	Score    float64 // 0 to 100
	Anomaly  float64 // 0 to 1, how unusual next to everyone else
	Model    float64 // 0 to 1, what the trained model thinks
	Reasons  []string
	Features Vector
	Chain    Chain // the hand-off chain the client is part of, if any
}

// minTenantClients is how many clients a tenant needs before it gets a
// baseline of its own. Smaller tenants are compared with all traffic,
// because a handful of clients says little about what normal looks like.
const minTenantClients = 30

// minExamples is how many of each label the model needs before its
// opinion is trusted. Until then, scores come from the anomaly part only.
const minExamples = 20

// Scorer turns a batch of clients into scores and learns as it goes.
type Scorer struct {
	model *Model
	train TrainConfig
}

// NewScorer wraps a model. Pass NewModel() for a fresh start or a model
// loaded from storage to carry on from before.
func NewScorer(m *Model) *Scorer {
	if m == nil {
		m = NewModel()
	}
	return &Scorer{model: m, train: DefaultTrain}
}

// Model returns the model, for saving.
func (s *Scorer) Model() *Model { return s.model }

// Score rates every client in the batch, then learns from the batch's
// labelled clients for next time. It learns after scoring, so a client is
// never judged by a model that has just been trained on that client.
func (s *Scorer) Score(clients []Client) []Result {
	if len(clients) == 0 {
		return nil
	}
	vs := make([]Vector, len(clients))
	chains := handoffChains(clients)
	for i := range clients {
		vs[i] = clients[i].Vector()
		vs[i][FeatHandoff] = chains[i].Strength()
	}
	global := NewBaseline(reference(clients, vs, func(*Client) bool { return true }))
	// Each API has its own idea of normal: a search API sees far more
	// requests per client than a checkout API. So clients are compared
	// with others on the same tenant when there are enough of them.
	byTenant := map[string]int{}
	for i := range clients {
		byTenant[clients[i].TenantID]++
	}
	baselines := make(map[string]Baseline, len(byTenant))
	for t, n := range byTenant {
		if n < minTenantClients {
			baselines[t] = global
			continue
		}
		baselines[t] = NewBaseline(reference(clients, vs, func(c *Client) bool { return c.TenantID == t }))
	}

	var examples []Example
	var pos, neg int
	results := make([]Result, len(clients))
	for i, c := range clients {
		z := baselines[c.TenantID].Z(vs[i])
		anomaly, aContrib := anomalyProbability(z)
		model, mContrib := s.model.Predict(z)

		r := Result{TenantID: c.TenantID, ClientID: c.ID, Anomaly: anomaly, Model: model, Features: vs[i], Chain: chains[i]}
		prob, contrib := anomaly, aContrib
		if s.model.Trained > 0 {
			prob = (anomaly + model) / 2
			for f := range contrib {
				contrib[f] = (aContrib[f] + mContrib[f]) / 2
			}
		}
		if floor := evidenceFloor(z); floor > prob {
			prob = floor
			for _, f := range absoluteFeatures {
				contrib[f] = aContrib[f]
			}
		}
		r.Score = math.Round(prob*10000) / 100
		r.Reasons = Reasons(contrib, 3)
		results[i] = r

		switch label := labelFor(&c); label {
		case labelBot:
			examples = append(examples, Example{Z: z, Bot: true})
			pos++
		case labelHuman:
			examples = append(examples, Example{Z: z, Bot: false})
			neg++
		}
	}

	if pos >= minExamples && neg >= minExamples {
		s.model.Train(examples, s.train)
	}
	return results
}

// baselineMinRequests is how many requests a client needs before it helps
// decide what normal looks like. Every client is still scored. But a client
// seen only a few times has noisy timing and ordering features, and a
// botnet that sends a few requests from each of thousands of addresses
// would otherwise outnumber real people and become the definition of
// normal, hiding itself and making people look strange.
const baselineMinRequests = 10

// minReference is how many well observed clients a baseline needs. With
// fewer, every client is used, since a tiny sample is worse than a noisy one.
const minReference = 10

// reference picks the vectors a baseline is built from: the clients that
// match keep, preferring those seen often enough to trust.
func reference(clients []Client, vs []Vector, keep func(*Client) bool) []Vector {
	var all, trusted []Vector
	for i := range clients {
		if !keep(&clients[i]) {
			continue
		}
		all = append(all, vs[i])
		if clients[i].Requests >= baselineMinRequests {
			trusted = append(trusted, vs[i])
		}
	}
	if len(trusted) >= minReference {
		return trusted
	}
	return all
}

type label int

const (
	labelNone label = iota
	labelBot
	labelHuman
)

// labelFor gives weak labels from what the proxy saw. They are not perfect,
// but there are many of them and the errors mostly cancel out. Clients
// caught only because of their score are never used as bot examples, so
// the model cannot feed on its own decisions.
func labelFor(c *Client) label {
	switch {
	case c.Requests >= 5 && float64(c.RuleHits) >= 0.5*float64(c.Requests):
		return labelBot
	case c.QuietAllows && c.Requests >= 10:
		return labelHuman
	}
	return labelNone
}
