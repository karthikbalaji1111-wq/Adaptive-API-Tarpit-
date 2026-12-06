package sim

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// LoadConfig describes a load test: a fixed number of workers sending the
// same request as fast as answers come back.
type LoadConfig struct {
	URL         string
	Host        string
	Headers     http.Header
	Concurrency int
	Duration    time.Duration
	// Warmup is excluded from the results, so connection setup and cold
	// caches do not skew them.
	Warmup time.Duration
	// Clients spreads requests over this many distinct client addresses
	// using X-Forwarded-For, so rate state is spread the way real traffic
	// spreads it. Zero sends no X-Forwarded-For.
	Clients int
}

// LoadResult holds what a load test measured.
type LoadResult struct {
	Requests   int64         `json:"requests"`
	Errors     int64         `json:"errors"`
	Status     map[int]int64 `json:"status"`
	Throughput float64       `json:"requests_per_second"`
	P50        time.Duration `json:"p50_ns"`
	P90        time.Duration `json:"p90_ns"`
	P99        time.Duration `json:"p99_ns"`
	P999       time.Duration `json:"p999_ns"`
	Max        time.Duration `json:"max_ns"`
}

func (r LoadResult) String() string {
	codes := make([]int, 0, len(r.Status))
	for c := range r.Status {
		codes = append(codes, c)
	}
	sort.Ints(codes)
	var status strings.Builder
	for _, c := range codes {
		fmt.Fprintf(&status, " %d:%d", c, r.Status[c])
	}
	return fmt.Sprintf("%8.0f req/s  p50 %-9s p90 %-9s p99 %-9s p99.9 %-9s errors %d  status%s",
		r.Throughput, r.P50.Round(time.Microsecond), r.P90.Round(time.Microsecond),
		r.P99.Round(time.Microsecond), r.P999.Round(time.Microsecond), r.Errors, status.String())
}

// Load runs a load test.
func Load(ctx context.Context, cfg LoadConfig) (LoadResult, error) {
	if cfg.Concurrency < 1 {
		cfg.Concurrency = 1
	}
	tr := &http.Transport{MaxIdleConns: cfg.Concurrency * 2, MaxIdleConnsPerHost: cfg.Concurrency * 2, DisableCompression: true}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 30 * time.Second}

	ctx, cancel := context.WithTimeout(ctx, cfg.Warmup+cfg.Duration)
	defer cancel()
	measureFrom := time.Now().Add(cfg.Warmup)

	var (
		mu      sync.Mutex
		samples = make([]time.Duration, 0, 1<<16)
		status  = map[int]int64{}
		errs    atomic.Int64
		seq     atomic.Int64
		wg      sync.WaitGroup
	)
	for range cfg.Concurrency {
		wg.Go(func() {
			local := make([]time.Duration, 0, 4096)
			localStatus := map[int]int64{}
			for ctx.Err() == nil {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.URL, nil)
				if err != nil {
					errs.Add(1)
					return
				}
				for k, v := range cfg.Headers {
					req.Header[k] = v
				}
				if cfg.Host != "" {
					req.Host = cfg.Host
				}
				if cfg.Clients > 0 {
					n := seq.Add(1) % int64(cfg.Clients)
					req.Header.Set("X-Forwarded-For", fmt.Sprintf("10.%d.%d.%d", n>>16&255, n>>8&255, n&255))
				}
				start := time.Now()
				resp, err := client.Do(req)
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				took := time.Since(start)
				if start.Before(measureFrom) || ctx.Err() != nil {
					continue
				}
				if err != nil {
					errs.Add(1)
					continue
				}
				local = append(local, took)
				localStatus[resp.StatusCode]++
			}
			mu.Lock()
			samples = append(samples, local...)
			for k, v := range localStatus {
				status[k] += v
			}
			mu.Unlock()
		})
	}
	wg.Wait()

	res := LoadResult{Requests: int64(len(samples)), Errors: errs.Load(), Status: status}
	if len(samples) == 0 {
		return res, fmt.Errorf("no successful requests to %s", cfg.URL)
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	res.Throughput = float64(len(samples)) / cfg.Duration.Seconds()
	res.P50 = pct(samples, 0.50)
	res.P90 = pct(samples, 0.90)
	res.P99 = pct(samples, 0.99)
	res.P999 = pct(samples, 0.999)
	res.Max = samples[len(samples)-1]
	return res, nil
}
