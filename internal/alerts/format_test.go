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

func TestLink(t *testing.T) {
	const base = "https://tarpit.example.com/"
	cases := []struct {
		msg  Message
		want string
	}{
		{Message{Tenant: "shop", Data: analytics.ClientSummary{ClientID: "abc"}}, "https://tarpit.example.com/t/shop/clients/abc"},
		{Message{Tenant: "shop", Data: analytics.ChainSummary{ChainID: "c9"}}, "https://tarpit.example.com/t/shop/clients"},
		{Message{Tenant: "shop", Data: CanaryFollow{Canary: "734218650"}}, "https://tarpit.example.com/t/shop/canaries?token=734218650"},
		{Message{Tenant: "shop", Type: EventPing}, "https://tarpit.example.com/t/shop/alerts"},
		{Message{Tenant: "a b", Data: analytics.ClientSummary{ClientID: "x/y"}}, "https://tarpit.example.com/t/a%20b/clients/x%2Fy"},
	}
	for _, c := range cases {
		if got := Link(base, c.msg); got != c.want {
			t.Errorf("Link(%+v) = %s, want %s", c.msg.Data, got, c.want)
		}
	}
	if got := Link("", cases[0].msg); got != "" {
		t.Errorf("no base gave %q", got)
	}

	// Slack gets the link in its own syntax, JSON as a field.
	msg := cases[0].msg
	msg.URL = cases[0].want
	body, _ := render(FormatSlack, msg)
	if !strings.Contains(string(body), "<https://tarpit.example.com/t/shop/clients/abc|Open in the dashboard>") {
		t.Errorf("slack body %s", body)
	}
	body, _ = render(FormatJSON, msg)
	var got Message
	if err := json.Unmarshal(body, &got); err != nil || got.URL != cases[0].want {
		t.Errorf("json url %q, %v", got.URL, err)
	}
}

// A bot picks the path it asks for, so it must not be able to write Slack
// markup into the channel.
func TestSlackEscapesBotText(t *testing.T) {
	msg := Message{Type: EventCanaryFollow, Tenant: "shop", URL: "https://tarpit.example.com/t/shop/canaries?token=1",
		Data: CanaryFollow{CanaryHit: analytics.CanaryHit{ClientID: "c1", IP: "203.0.113.9", Path: "/items/<!channel> & <https://evil.example|login>"}}}
	raw, err := render(FormatSlack, msg)
	if err != nil {
		t.Fatal(err)
	}
	var slack map[string]string
	if err := json.Unmarshal(raw, &slack); err != nil {
		t.Fatal(err)
	}
	text := slack["text"]
	if strings.Contains(text, "<!channel>") || strings.Contains(text, "<https://evil") {
		t.Fatalf("bot markup reached Slack: %s", text)
	}
	if !strings.Contains(text, "/items/&lt;!channel&gt; &amp; &lt;https://evil.example|login&gt;") {
		t.Fatalf("path not escaped as expected: %s", text)
	}
	if !strings.HasSuffix(text, " <https://tarpit.example.com/t/shop/canaries?token=1|Open in the dashboard>") {
		t.Fatalf("our own link was escaped too: %s", text)
	}
}
