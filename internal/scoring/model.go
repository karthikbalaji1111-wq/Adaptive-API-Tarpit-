package scoring

import (
	"encoding/json"
	"math"
	"slices"
	"sort"
)

// Baseline describes what normal looks like right now: the median of each
// feature and how much clients usually differ from it.
//
// Median and MAD (median absolute deviation) are used instead of mean and
// standard deviation because a handful of very loud bots would drag a mean
// towards themselves and hide in their own noise. The median does not move.
type Baseline struct {
	Median Vector
	Spread Vector
}

// minSpread stops a feature where nearly everyone has the same value from
// turning tiny differences into huge scores. Rate is compared on a log
// scale (see logScale), so its spread of 1 means about 2.7 times faster.
// Ratios that depend on taste, such as how often a person sends a Referer
// or opens an item nobody else wants, vary by at least a tenth.
var minSpread = Vector{
	FeatRate:         1,
	FeatPathBreadth:  0.05,
	FeatErrorRatio:   0.05,
	FeatNoReferer:    0.1,
	FeatRegularity:   0.05,
	FeatSequential:   0.05,
	FeatHeaderRarity: 0.05,
	FeatTLSMismatch:  0.05,
	FeatHandoff:      0.05,
	FeatInconsistent: 0.05,
	FeatLoneItems:    0.1,
}

// logScale puts request rate on a log scale before it is compared.
// Rates span several orders of magnitude, from one request an hour to
// thousands a minute. On a plain scale, a crowd of very slow clients, such
// as a botnet spreading its crawl thin over many addresses, pulls the
// median and spread so low that ordinary people look extreme. On a log
// scale, being twice as fast counts the same at every speed.
func logScale(v Vector) Vector {
	v[FeatRate] = math.Log1p(math.Max(v[FeatRate], 0))
	return v
}

// NewBaseline builds a baseline from a batch of feature vectors.
func NewBaseline(vs []Vector) Baseline {
	var b Baseline
	if len(vs) == 0 {
		b.Spread = minSpread
		return b
	}
	scaled := make([]Vector, len(vs))
	for i := range vs {
		scaled[i] = logScale(vs[i])
	}
	vs = scaled
	col := make([]float64, len(vs))
	for f := 0; f < numFeatures; f++ {
		for i := range vs {
			col[i] = vs[i][f]
		}
		med := median(col)
		for i := range vs {
			col[i] = math.Abs(vs[i][f] - med)
		}
		// 1.4826 scales MAD to match a standard deviation for normal data.
		b.Median[f] = med
		b.Spread[f] = math.Max(1.4826*median(col), minSpread[f])
	}
	for _, f := range absoluteFeatures {
		b.Median[f], b.Spread[f] = 0, minSpread[f]
	}
	return b
}

// absoluteFeatures are measured against zero instead of the crowd. A
// real browser never contradicts itself, so the right baseline is none at
// all, and a crowd of disguised bots must not be able to make
// contradictions look normal by outnumbering people.
var absoluteFeatures = []int{FeatInconsistent}

// evidenceFloor is the lowest probability a client gets from features
// that are evidence on their own, whatever the trained model says. The
// model learns from bots the rules caught, which mostly do not pretend
// to be browsers, so it would otherwise learn to ignore contradictions.
func evidenceFloor(z Vector) float64 {
	sum := 0.0
	for _, f := range absoluteFeatures {
		sum += anomalyWeights[f] * z[f]
	}
	return sigmoid(sum - anomalyOffset)
}

// Z returns how many spreads above normal each feature is. Values below
// normal are clipped to zero, since only the suspicious direction counts.
// Very large values are capped so one feature cannot swamp the rest.
func (b Baseline) Z(v Vector) Vector {
	v = logScale(v)
	var z Vector
	for f := range v {
		z[f] = clamp((v[f]-b.Median[f])/b.Spread[f], 0, 10)
	}
	return z
}

// anomalyWeights says how much each feature counts when there is no
// trained model yet. They are deliberately modest; the model takes over
// once it has seen enough examples.
var anomalyWeights = Vector{
	FeatRate:         1.0,
	FeatPathBreadth:  0.6,
	FeatErrorRatio:   0.7,
	FeatNoReferer:    0.4,
	FeatRegularity:   0.8,
	FeatSequential:   0.9,
	FeatHeaderRarity: 0.5,
	FeatTLSMismatch:  1.0,
	FeatHandoff:      1.0,
	FeatInconsistent: 0.8,
	FeatLoneItems:    0.5,
}

// anomalyOffset sets how unusual a client must be before its score climbs.
// A single strong feature about six spreads out gives a coin flip, and so
// does a mild oddity across several features at once. Normal people are
// a little unusual in one way or another all the time, so the bar is high.
const anomalyOffset = 6

// anomalyProbability maps z scores to a 0 to 1 chance of being unusual.
func anomalyProbability(z Vector) (float64, Vector) {
	var contrib Vector
	sum := 0.0
	for f := range z {
		contrib[f] = anomalyWeights[f] * z[f]
		sum += contrib[f]
	}
	return sigmoid(sum - anomalyOffset), contrib
}

// Model is a logistic regression over z scores. It is small enough to
// explain: each weight says how much one feature pushes towards "bot".
type Model struct {
	Weights Vector  `json:"weights"`
	Bias    float64 `json:"bias"`

	// Trained counts the batches it has learned from.
	Trained int `json:"trained"`
}

// NewModel starts from the anomaly weights, so an untrained model already
// behaves sensibly.
func NewModel() *Model {
	return &Model{Weights: anomalyWeights, Bias: -anomalyOffset}
}

// Predict returns the probability of bot and each feature's share of it.
func (m *Model) Predict(z Vector) (float64, Vector) {
	var contrib Vector
	sum := m.Bias
	for f := range z {
		contrib[f] = m.Weights[f] * z[f]
		sum += contrib[f]
	}
	return sigmoid(sum), contrib
}

// Example is one labelled training point.
type Example struct {
	Z   Vector
	Bot bool
}

// TrainConfig controls Train.
type TrainConfig struct {
	Epochs       int
	LearningRate float64
	L2           float64
}

// DefaultTrain is tuned for batches of a few hundred to a few thousand
// examples arriving every few seconds.
var DefaultTrain = TrainConfig{Epochs: 20, LearningRate: 0.05, L2: 0.01}

// Train updates the model with gradient descent. The two classes are
// weighted equally however many of each there are, because bots are
// usually rare and the model would otherwise learn that everyone is human.
// Weights are kept non-negative: every feature was built so that bigger is
// more suspicious, and a negative weight would let a bot lower its score
// by turning one of them up.
func (m *Model) Train(examples []Example, cfg TrainConfig) {
	var pos, neg int
	for _, e := range examples {
		if e.Bot {
			pos++
		} else {
			neg++
		}
	}
	if pos == 0 || neg == 0 {
		return
	}
	wPos := float64(len(examples)) / (2 * float64(pos))
	wNeg := float64(len(examples)) / (2 * float64(neg))

	for epoch := 0; epoch < cfg.Epochs; epoch++ {
		var grad Vector
		gradBias := 0.0
		for _, e := range examples {
			p, _ := m.Predict(e.Z)
			y, w := 0.0, wNeg
			if e.Bot {
				y, w = 1, wPos
			}
			diff := w * (p - y)
			for f := range grad {
				grad[f] += diff * e.Z[f]
			}
			gradBias += diff
		}
		n := float64(len(examples))
		for f := range m.Weights {
			g := grad[f]/n + cfg.L2*m.Weights[f]
			m.Weights[f] = math.Max(0, m.Weights[f]-cfg.LearningRate*g)
		}
		m.Bias -= cfg.LearningRate * gradBias / n
	}
	m.Trained++
}

// MarshalBinary lets the model be saved, so a restart keeps what it learned.
func (m *Model) MarshalBinary() ([]byte, error) { return json.Marshal(m) }

// UnmarshalBinary restores a saved model. A model saved before a feature
// was added has fewer weights; the new ones start from the anomaly
// weights, as they would in a fresh model.
func (m *Model) UnmarshalBinary(b []byte) error {
	var raw struct {
		Weights []float64 `json:"weights"`
		Bias    float64   `json:"bias"`
		Trained int       `json:"trained"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	m.Weights = anomalyWeights
	copy(m.Weights[:], raw.Weights)
	m.Bias, m.Trained = raw.Bias, raw.Trained
	return nil
}

// Reasons returns plain descriptions of the features that added the most
// to a score, largest first, ignoring ones that barely mattered.
func Reasons(contrib Vector, limit int) []string {
	idx := make([]int, numFeatures)
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return contrib[idx[a]] > contrib[idx[b]] })
	var out []string
	for _, f := range idx {
		if len(out) == limit || contrib[f] < 0.5 {
			break
		}
		out = append(out, featureInfo[f].reason)
	}
	return out
}

func sigmoid(x float64) float64 { return 1 / (1 + math.Exp(-x)) }

func clamp(x, lo, hi float64) float64 { return math.Min(math.Max(x, lo), hi) }

func median(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}
