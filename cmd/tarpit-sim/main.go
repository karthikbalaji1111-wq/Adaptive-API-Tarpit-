// Command tarpit-sim drives traffic at a protected API.
//
// "tarpit-sim mix" plays people and several kinds of bot at once and
// reports how each was treated. "tarpit-sim load" sends one kind
// of request as fast as it can and reports throughput and latency.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/sim"
)

const usage = `Usage:
  tarpit-sim mix  [flags]   play a mix of clients and report how each was treated
  tarpit-sim load [flags]   measure throughput and latency for one request
  tarpit-sim report FILE    print a report saved by "mix -json" as text

Run "tarpit-sim <command> -h" for the flags of each command.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "tarpit-sim:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return errors.New("missing command")
	}
	switch args[0] {
	case "mix":
		return runMix(ctx, args[1:], out)
	case "load":
		return runLoad(ctx, args[1:], out)
	case "report":
		return runReport(args[1:], out)
	case "-h", "--help", "help":
		fmt.Fprint(out, usage)
		return nil
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func runMix(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("mix", flag.ContinueOnError)
	var (
		target   = fs.String("target", "http://localhost:8080", "proxy to send traffic through")
		truth    = fs.String("truth", "http://localhost:8000", "upstream API, read once to learn the real data")
		host     = fs.String("host", "", "Host header to send, to pick a tenant")
		duration = fs.Duration("duration", time.Minute, "how long to run")
		humans   = fs.Int("humans", 20, "people browsing")
		scrapers = fs.Int("scrapers", 3, "scrapers that admit what they are")
		stealth  = fs.Int("stealth", 3, "crawlers that pretend to be browsers")
		botnets  = fs.Int("botnets", 1, "botnets, each one crawl spread over many addresses")
		size     = fs.Int("botnet-size", 200, "addresses per botnet or impersonator")
		headless = fs.Int("headless", 2, "headless browsers clicking through pages")
		imperson = fs.Int("impersonators", 1, "crawlers that copy Chrome exactly and rotate addresses")
		agents   = fs.Int("agents", 2, "AI agents fetching pages for a language model")
		ja4      = fs.String("ja4-header", "", "send each client's TLS fingerprint in this header, as a TLS-terminating edge would")
		script   = fs.Bool("session-script", false, "browsers run the proxy's session.js before they start, as a page that loads it would")
		seed     = fs.Uint64("seed", 1, "random seed, for repeatable runs")
		asJSON   = fs.Bool("json", false, "print the report as JSON")
		control  = fs.String("control", "", "control plane URL; when set, also report how many addresses the scorer flagged")
		token    = fs.String("token", os.Getenv("TARPIT_TOKEN"), "token for reading the tenant's analytics (default $TARPIT_TOKEN)")
		tenant   = fs.String("tenant", "demo", "tenant the traffic belongs to")
		settle   = fs.Duration("settle", 25*time.Second, "how long to wait after the run for the scorer to rate the last requests")
		flagAt   = fs.Float64("flag-at", 50, "peak risk at or above which an address counts as flagged")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *duration <= 0 {
		return errors.New("-duration must be positive")
	}

	client := &http.Client{Timeout: 30 * time.Second}
	t, err := sim.LoadTruth(ctx, client, strings.TrimRight(*truth, "/"))
	if err != nil {
		return err
	}
	rep := sim.Run(ctx, sim.Config{
		Target:   strings.TrimRight(*target, "/"),
		Truth:    *truth,
		Host:     *host,
		Duration: *duration,
		Counts: map[sim.Kind]int{
			sim.Human:        *humans,
			sim.Scraper:      *scrapers,
			sim.Stealth:      *stealth,
			sim.Botnet:       *botnets,
			sim.Headless:     *headless,
			sim.Impersonator: *imperson,
			sim.Agent:        *agents,
		},
		BotnetSize:    *size,
		JA4Header:     *ja4,
		SessionScript: *script,
		Seed:          *seed,
	}, t)
	if *control != "" {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(*settle):
		}
		cfg := sim.JudgeConfig{Control: *control, Token: *token, Tenant: *tenant, Threshold: *flagAt}
		if err := sim.Judge(ctx, client, cfg, rep); err != nil {
			return err
		}
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	rep.Write(out)
	return nil
}

func runLoad(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	var (
		url         = fs.String("url", "http://localhost:8080/api/products/1", "URL to request")
		host        = fs.String("host", "", "Host header to send, to pick a tenant")
		concurrency = fs.Int("c", 64, "concurrent workers")
		duration    = fs.Duration("duration", 30*time.Second, "how long to measure")
		warmup      = fs.Duration("warmup", 5*time.Second, "how long to run before measuring")
		clients     = fs.Int("clients", 0, "spread requests over this many client addresses (0 sends none)")
		asJSON      = fs.Bool("json", false, "print the result as JSON")
		headers     headerFlag
	)
	fs.Var(&headers, "H", `extra header, "Name: value" (repeatable)`)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *duration <= 0 || *concurrency < 1 {
		return errors.New("-duration and -c must be positive")
	}
	res, err := sim.Load(ctx, sim.LoadConfig{
		URL:         *url,
		Host:        *host,
		Headers:     http.Header(headers),
		Concurrency: *concurrency,
		Duration:    *duration,
		Warmup:      *warmup,
		Clients:     *clients,
	})
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(res)
	}
	_, err = fmt.Fprintln(out, res)
	return err
}

func runReport(args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("report takes one file")
	}
	f, err := os.Open(args[0]) //nolint:gosec // the person running the tool names the file
	if err != nil {
		return err
	}
	defer f.Close()
	rep, err := sim.ReadReport(f)
	if err != nil {
		return err
	}
	rep.Write(out)
	return nil
}

// headerFlag collects repeated -H "Name: value" flags.
type headerFlag http.Header

func (h *headerFlag) String() string { return "" }

func (h *headerFlag) Set(v string) error {
	name, value, ok := strings.Cut(v, ":")
	name = strings.TrimSpace(name)
	if !ok || name == "" {
		return fmt.Errorf("header %q is not in Name: value form", v)
	}
	if *h == nil {
		*h = headerFlag{}
	}
	http.Header(*h).Add(name, strings.TrimSpace(value))
	return nil
}
