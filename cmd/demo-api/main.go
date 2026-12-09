// Command demo-api is a small product catalog API used as the thing being
// protected in local runs and demos. It stands in for any real API.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type product struct {
	ID       int     `json:"id"`
	Name     string  `json:"name"`
	Category string  `json:"category"`
	Price    float64 `json:"price"`
	Stock    int     `json:"stock"`
}

// defaultProducts is the catalog size when DEMO_PRODUCTS is not set.
const defaultProducts = 200

// catalog builds a fixed list of n products so responses are stable.
func catalog(n int) []product {
	categories := []string{"laptops", "phones", "audio", "cameras", "monitors"}
	items := make([]product, 0, n)
	for i := 1; i <= n; i++ {
		cat := categories[i%len(categories)]
		items = append(items, product{
			ID:       i,
			Name:     fmt.Sprintf("%s item %d", strings.TrimSuffix(cat, "s"), i),
			Category: cat,
			Price:    float64(4999+(i*7919)%150000) / 100,
			Stock:    (i * 31) % 120,
		})
	}
	return items
}

func newHandler(products int) http.Handler {
	items := catalog(products)
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/products", func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		const size = 20
		start := min((page-1)*size, len(items))
		end := min(start+size, len(items))
		writeJSON(w, http.StatusOK, map[string]any{"page": page, "items": items[start:end], "total": len(items)})
	})
	one := func(w http.ResponseWriter, raw string) {
		id, err := strconv.Atoi(raw)
		if err != nil || id < 1 || id > len(items) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		writeJSON(w, http.StatusOK, items[id-1])
	}
	mux.HandleFunc("GET /api/products/{id}", func(w http.ResponseWriter, r *http.Request) { one(w, r.PathValue("id")) })
	// The same record by query, as many APIs ask for one.
	mux.HandleFunc("GET /api/product", func(w http.ResponseWriter, r *http.Request) { one(w, r.URL.Query().Get("id")) })
	mux.HandleFunc("GET /api/search", func(w http.ResponseWriter, r *http.Request) {
		q := strings.ToLower(r.URL.Query().Get("q"))
		var hits []product
		for _, p := range items {
			if q != "" && strings.Contains(p.Name, q) {
				hits = append(hits, p)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"query": q, "items": hits})
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "demo-api:", err)
		os.Exit(1)
	}
}

func run() error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", "demo-api")
	addr := os.Getenv("DEMO_LISTEN_ADDR")
	if addr == "" {
		addr = ":8000"
	}
	// A bigger catalog makes the simulator's traffic look more like a real
	// shop, where a crawl touches items that people rarely open.
	products := defaultProducts
	if v := os.Getenv("DEMO_PRODUCTS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1_000_000 {
			return fmt.Errorf("DEMO_PRODUCTS must be a number from 1 to 1000000, got %q", v)
		}
		products = n
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{Addr: addr, Handler: newHandler(products), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	log.Info("demo api listening", "addr", addr, "products", products)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
