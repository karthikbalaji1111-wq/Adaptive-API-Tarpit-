package events

import (
	"math"
	"strconv"
	"unicode/utf8"
)

// Longest method, path and user agent kept in an event, in bytes. A client
// chooses all three and may send up to 64 KiB of each, so without a cap
// every request could store that much in Kafka and ClickHouse. Real ones
// are far shorter.
const (
	MaxMethod    = 32
	MaxPath      = 2048
	MaxUserAgent = 512
)

// clip cuts s to at most n bytes without splitting a UTF-8 character.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// timeLayout is a form ClickHouse reads directly into a DateTime64.
const timeLayout = "2006-01-02 15:04:05.000"

// AppendJSON adds the event to b as one JSON object. It writes the fields
// by hand because every request sends an event, and reflection based
// encoding cost several times more than the rest of sending it.
func (e *Event) AppendJSON(b []byte) []byte {
	b = append(b, `{"ts":"`...)
	b = e.Time.UTC().AppendFormat(b, timeLayout)
	b = append(b, '"')
	b = appendStringField(b, "proxy_id", e.ProxyID)
	b = appendStringField(b, "tenant_id", e.TenantID)
	b = appendStringField(b, "client_id", e.ClientID)
	b = appendStringField(b, "ip", e.IP)
	b = appendStringField(b, "method", clip(e.Method, MaxMethod))
	b = appendStringField(b, "path", clip(e.Path, MaxPath))
	b = appendStringField(b, "user_agent", clip(e.UserAgent, MaxUserAgent))
	b = appendStringField(b, "tls_hash", e.TLSHash)
	b = appendStringField(b, "header_shape", e.HeaderShape)
	b = append(b, `,"client_flags":`...)
	b = strconv.AppendUint(b, uint64(e.ClientFlags), 10)
	b = append(b, `,"has_referer":`...)
	b = strconv.AppendBool(b, e.Referer)
	b = appendStringField(b, "action", e.Action)
	b = appendStringField(b, "rule", e.Rule)
	b = appendStringField(b, "monitored_rule", e.MonitoredRule)
	b = append(b, `,"policy_version":`...)
	b = strconv.AppendInt(b, e.PolicyVersion, 10)
	b = append(b, `,"rate_per_minute":`...)
	b = appendFloat(b, e.RatePerMinute)
	b = append(b, `,"risk_score":`...)
	b = appendFloat(b, e.RiskScore)
	b = append(b, `,"status":`...)
	b = strconv.AppendInt(b, int64(e.Status), 10)
	b = append(b, `,"bytes_out":`...)
	b = strconv.AppendInt(b, e.BytesOut, 10)
	b = append(b, `,"duration_ms":`...)
	b = appendFloat(b, e.DurationMS)
	return append(b, '}')
}

// MarshalJSON implements json.Marshaler.
func (e Event) MarshalJSON() ([]byte, error) {
	return e.AppendJSON(make([]byte, 0, 512)), nil
}

func appendStringField(b []byte, name, value string) []byte {
	b = append(b, ',', '"')
	b = append(b, name...)
	b = append(b, '"', ':')
	return appendString(b, value)
}

// appendFloat writes f the way encoding/json does. JSON has no NaN or
// infinity, so those are written as 0 rather than breaking the line.
func appendFloat(b []byte, f float64) []byte {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return append(b, '0')
	}
	format := byte('f')
	if abs := math.Abs(f); abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	b = strconv.AppendFloat(b, f, format, -1, 64)
	if format == 'e' {
		// Turn 1e-07 into 1e-7, as encoding/json does.
		if n := len(b); n >= 4 && b[n-4] == 'e' && b[n-3] == '-' && b[n-2] == '0' {
			b[n-2] = b[n-1]
			b = b[:n-1]
		}
	}
	return b
}

const hexDigits = "0123456789abcdef"

// appendString writes s as a JSON string with the same escaping as
// encoding/json, including <, > and &, and with bad UTF-8 replaced.
func appendString(b []byte, s string) []byte {
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&' {
				i++
				continue
			}
			b = append(b, s[start:i]...)
			switch c {
			case '"', '\\':
				b = append(b, '\\', c)
			case '\n':
				b = append(b, '\\', 'n')
			case '\r':
				b = append(b, '\\', 'r')
			case '\t':
				b = append(b, '\\', 't')
			case '\b':
				b = append(b, '\\', 'b')
			case '\f':
				b = append(b, '\\', 'f')
			default:
				b = append(b, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b = append(b, s[start:i]...)
			b = append(b, `\ufffd`...)
			i += size
			start = i
			continue
		}
		// These two break JavaScript string literals.
		if r == '\u2028' || r == '\u2029' {
			b = append(b, s[start:i]...)
			b = append(b, '\\', 'u', '2', '0', '2', hexDigits[r&0xf])
			i += size
			start = i
			continue
		}
		i += size
	}
	b = append(b, s[start:]...)
	return append(b, '"')
}
