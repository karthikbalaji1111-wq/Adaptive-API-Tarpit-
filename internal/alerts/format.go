package alerts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/analytics"
)

// Body formats a webhook can ask for.
const (
	// FormatJSON sends the Message as it is. It is the default.
	FormatJSON = "json"
	// FormatSlack sends one line of text in the shape Slack incoming
	// webhooks expect. Mattermost and Rocket.Chat accept it too.
	FormatSlack = "slack"
)

// Formats lists the body formats.
var Formats = []string{FormatJSON, FormatSlack}

// ValidFormat reports whether f is a known format. Empty means JSON.
func ValidFormat(f string) bool { return f == "" || slices.Contains(Formats, f) }

// slackEscaper escapes the three characters Slack gives meaning to in
// message text.
var slackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// render turns msg into the body for a format.
func render(format string, msg Message) ([]byte, error) {
	if format == FormatSlack {
		// Paths and ids come from the bots themselves. Escaped, a path such
		// as /items/<!channel> cannot ping a channel or hide a link.
		text := slackEscaper.Replace(Summary(msg))
		if msg.URL != "" {
			// Slack's own link syntax shows a short clickable label.
			text += " <" + msg.URL + "|Open in the dashboard>"
		}
		// Keep < and > as they are rather than escaped, so the body
		// reads the same in a receiver's logs as in the channel.
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(map[string]string{"text": text}); err != nil {
			return nil, err
		}
		return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
	}
	return json.Marshal(msg)
}

// Link returns the dashboard page about msg under base, or "" when base
// is empty.
func Link(base string, msg Message) string {
	if base == "" {
		return ""
	}
	page := strings.TrimRight(base, "/") + "/t/" + url.PathEscape(msg.Tenant)
	switch d := msg.Data.(type) {
	case analytics.ClientSummary:
		return page + "/clients/" + url.PathEscape(d.ClientID)
	case analytics.ChainSummary:
		return page + "/clients"
	case CanaryFollow:
		if d.Canary != "" {
			return page + "/canaries?token=" + url.QueryEscape(d.Canary)
		}
		return page + "/clients/" + url.PathEscape(d.ClientID)
	}
	return page + "/alerts"
}

// Summary is a one line description of msg for people.
func Summary(msg Message) string {
	head := "Tarpit [" + msg.Tenant + "]: "
	switch d := msg.Data.(type) {
	case analytics.ClientSummary:
		acted := uint64(0)
		for action, n := range d.ByAction {
			if action != "allow" {
				acted += n
			}
		}
		line := fmt.Sprintf("client %s at %s flagged with risk %.0f, %d requests, %d acted on.",
			d.ClientID, d.IP, d.RiskScore, d.Requests, acted)
		if len(d.Reasons) > 0 {
			line += " Reasons: " + strings.Join(d.Reasons, ", ") + "."
		}
		return head + line
	case analytics.ChainSummary:
		return head + fmt.Sprintf("linked crawl %s across %d addresses, peak risk %.0f.", d.ChainID, d.Clients, d.PeakRisk)
	case CanaryFollow:
		line := fmt.Sprintf("client %s at %s asked for %s, a record that exists only in fake data.", d.ClientID, d.IP, d.Path)
		if r := d.ReceivedBy; r != nil {
			line += fmt.Sprintf(" It was served to client %s at %s on %s.", r.ClientID, r.IP, r.FirstSeen.UTC().Format("2 Jan 15:04 UTC"))
		}
		return head + line
	}
	if msg.Type == EventPing {
		return head + "test delivery. This webhook is working."
	}
	return head + msg.Type
}
