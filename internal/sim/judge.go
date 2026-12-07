package sim

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// JudgeConfig says where to read the scorer's verdicts after a run.
type JudgeConfig struct {
	Control   string // control plane base URL
	Token     string // a token that may read the tenant's analytics
	Tenant    string
	Threshold float64 // peak risk at or above this counts as flagged
}

// Judge asks the control plane how risky each address looked to the
// scorer, and counts per kind how many addresses were flagged. What a bot
// was served shows how it was treated; this shows whether it was spotted,
// which matters for a botnet whose addresses rarely come back.
func Judge(ctx context.Context, client *http.Client, cfg JudgeConfig, rep *Report) error {
	u := strings.TrimRight(cfg.Control, "/") + "/v1/tenants/" + url.PathEscape(cfg.Tenant) +
		"/analytics/clients?window=1h&limit=500"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("read verdicts: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("read verdicts: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	// risk_score is the scorer's latest verdict; peak_risk is the highest
	// score the proxy used on a request. A botnet address may never come
	// back after being scored, so only the first shows it was spotted.
	var clients []struct {
		IP        string  `json:"ip"`
		RiskScore float64 `json:"risk_score"`
		PeakRisk  float64 `json:"peak_risk"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&clients); err != nil {
		return fmt.Errorf("read verdicts: %w", err)
	}

	// One address can show up as several clients if its headers changed.
	peak := map[string]float64{}
	for _, c := range clients {
		peak[c.IP] = max(peak[c.IP], c.RiskScore, c.PeakRisk)
	}
	rep.mu.Lock()
	defer rep.mu.Unlock()
	for _, k := range rep.Kinds {
		k.Flagged = 0
		for ip := range k.addrs {
			if peak[ip] >= cfg.Threshold {
				k.Flagged++
			}
		}
	}
	rep.Judged = true
	return nil
}
