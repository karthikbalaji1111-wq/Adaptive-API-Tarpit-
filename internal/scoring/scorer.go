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
	byTenant := map[string][]Vector{}
	for i := range clients {
		vs[i] = clients[i].Vector()
		byTenant[clients[i].TenantID] = append(byTenant[clients[i].TenantID], vs[i])
	}
	// Each API has its own idea of normal: a search API sees far more
	// requests per client than a checkout API. So clients are compared
	// with others on the same tenant when there are enough of them.
	global := NewBaseline(vs)
	baselines := make(map[string]Baseline, len(byTenant))
	for t, tv := range byTenant {
		if len(tv) >= minTenantClients {
			baselines[t] = NewBaseline(tv)
		} else {
			baselines[t] = global
		}
	}

	var examples []Example
	var pos, neg int
	results := make([]Result, len(clients))
	for i, c := range clients {
		z := baselines[c.TenantID].Z(vs[i])
		anomaly, aContrib := anomalyProbability(z)
		model, mContrib := s.model.Predict(z)

		r := Result{TenantID: c.TenantID, ClientID: c.ID, Anomaly: anomaly, Model: model, Features: vs[i]}
		prob, contrib := anomaly, aContrib
		if s.model.Trained > 0 {
			prob = (anomaly + model) / 2
			for f := range contrib {
				contrib[f] = (aContrib[f] + mContrib[f]) / 2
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
