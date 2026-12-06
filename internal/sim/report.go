package sim

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"sync"
	"text/tabwriter"
	"time"
)

// outcome is what one request looked like to the client.
type outcome struct {
	status   int
	latency  time.Duration
	failed   bool // no answer at all
	cutOff   bool // the run ended while the answer was still trickling in
	records  int
	fake     int
	canaries int
}

// KindStats sums up how one kind of client was treated.
type KindStats struct {
	Clients   int           `json:"clients"`
	Requests  int           `json:"requests"`
	Status    map[int]int   `json:"status"`
	Failed    int           `json:"failed"`
	CutOff    int           `json:"cut_off"`
	Records   int           `json:"records"`
	Fake      int           `json:"fake_records"`
	Canaries  int           `json:"canaries"`
	Slow      int           `json:"slow"`
	P50       time.Duration `json:"p50_ns"`
	P95       time.Duration `json:"p95_ns"`
	Max       time.Duration `json:"max_ns"`
	latencies []time.Duration
}

// Refused is the share of requests answered 403 or 429.
func (k *KindStats) Refused() float64 {
	if k.Requests == 0 {
		return 0
	}
	return float64(k.Status[403]+k.Status[429]) / float64(k.Requests)
}

// FakeShare is the share of returned records that were not real.
func (k *KindStats) FakeShare() float64 {
	if k.Records == 0 {
		return 0
	}
	return float64(k.Fake+k.Canaries) / float64(k.Records)
}

// slowAfter is how long an answer takes before the report counts it as slowed.
const slowAfter = 2 * time.Second

// Slowed is the share of requests that took over two seconds.
func (k *KindStats) Slowed() float64 {
	if k.Requests == 0 {
		return 0
	}
	return float64(k.Slow) / float64(k.Requests)
}

// Report is the result of a run.
type Report struct {
	mu    sync.Mutex
	Kinds map[Kind]*KindStats `json:"kinds"`
}

func newReport() *Report {
	r := &Report{Kinds: map[Kind]*KindStats{}}
	for _, k := range Kinds {
		r.Kinds[k] = &KindStats{Status: map[int]int{}}
	}
	return r
}

func (r *Report) record(kind Kind, o outcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := r.Kinds[kind]
	k.Requests++
	switch {
	case o.failed:
		k.Failed++
	case o.cutOff:
		k.CutOff++
		k.Status[o.status]++
	default:
		k.Status[o.status]++
	}
	k.Records += o.records
	k.Fake += o.fake
	k.Canaries += o.canaries
	k.latencies = append(k.latencies, o.latency)
}

func (r *Report) finish() {
	for _, k := range r.Kinds {
		if len(k.latencies) == 0 {
			continue
		}
		sort.Slice(k.latencies, func(i, j int) bool { return k.latencies[i] < k.latencies[j] })
		k.P50 = pct(k.latencies, 0.50)
		k.P95 = pct(k.latencies, 0.95)
		k.Max = k.latencies[len(k.latencies)-1]
		k.Slow = len(k.latencies) - sort.Search(len(k.latencies), func(i int) bool { return k.latencies[i] > slowAfter })
	}
}

func pct(sorted []time.Duration, q float64) time.Duration {
	i := int(q * float64(len(sorted)-1))
	return sorted[i]
}

// ReadReport loads a report saved as JSON.
func ReadReport(r io.Reader) (*Report, error) {
	rep := newReport()
	if err := json.NewDecoder(r).Decode(rep); err != nil {
		return nil, fmt.Errorf("read report: %w", err)
	}
	for _, k := range Kinds {
		if rep.Kinds[k] == nil {
			rep.Kinds[k] = &KindStats{Status: map[int]int{}}
		}
	}
	return rep, nil
}

// Write prints the report as plain aligned text.
func (r *Report) Write(w io.Writer) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "kind\tclients\trequests\trefused\tslowed >2s\tfake records\tcanaries\tp50\tp95\t")
	for _, kind := range Kinds {
		k := r.Kinds[kind]
		if k.Clients == 0 {
			continue
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%.1f%%\t%.1f%%\t%.1f%%\t%d\t%s\t%s\t\n",
			kind, k.Clients, k.Requests, 100*k.Refused(), 100*k.Slowed(), 100*k.FakeShare(), k.Canaries,
			k.P50.Round(time.Millisecond), k.P95.Round(time.Millisecond))
	}
	_ = tw.Flush()
}
