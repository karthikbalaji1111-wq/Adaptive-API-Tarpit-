package alerts

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/analytics"
)

func TestSummary(t *testing.T) {
	client := Message{Type: EventClientFlagged, Tenant: "shop", Data: analytics.ClientSummary{
		ClientID: "abc", IP: "203.0.113.9", RiskScore: 94.4, Requests: 120,
		ByAction: map[string]uint64{"allow": 20, "deceive": 100}, Reasons: []string{"rate", "inconsistent"},
	}}
	want := "Tarpit [shop]: client abc at 203.0.113.9 flagged with risk 94, 120 requests, 100 acted on. Reasons: rate, inconsistent."
	if got := Summary(client); got != want {
		t.Errorf("client:\n got %s\nwant %s", got, want)
	}
	chain := Message{Type: EventChainDetected, Tenant: "shop", Data: analytics.ChainSummary{ChainID: "c9", Clients: 37, PeakRisk: 98}}
	if got := Summary(chain); got != "Tarpit [shop]: linked crawl c9 across 37 addresses, peak risk 98." {
		t.Errorf("chain: %s", got)
	}
	if got := Summary(Message{Type: EventPing, Tenant: "shop"}); !strings.Contains(got, "test delivery") {
		t.Errorf("ping: %s", got)
	}
}

func TestRender(t *testing.T) {
	msg := Message{ID: "d1", Type: EventPing, Tenant: "shop"}
	raw, err := render(FormatSlack, msg)
	if err != nil {
		t.Fatal(err)
	}
	var slack map[string]string
	if err := json.Unmarshal(raw, &slack); err != nil || len(slack) != 1 || !strings.HasPrefix(slack["text"], "Tarpit [shop]") {
		t.Errorf("slack body: %s", raw)
	}
	for _, f := range []string{"", FormatJSON} {
		raw, _ := render(f, msg)
		var back Message
		if err := json.Unmarshal(raw, &back); err != nil || back.ID != "d1" {
			t.Errorf("format %q: %s", f, raw)
		}
	}
	if !ValidFormat("") || !ValidFormat(FormatSlack) || ValidFormat("xml") {
		t.Error("ValidFormat")
	}
}
