// Package deception turns a real API response into a believable fake.
//
// The trick is to keep the exact shape of the real response, so a scraper's
// parser keeps working and nothing looks off, while quietly changing the
// values that matter: prices, counts, scores. Every change is decided by a
// seed made from the client id, so the same client always sees the same
// fake numbers. A scraper that checks its own data for consistency will
// find nothing wrong.
//
// Each fake list also gets one extra record whose id is a canary: a value
// tied to this client. If that id ever shows up somewhere else, we know
// exactly which client copied the data.
package deception

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
)

// Mutator rewrites JSON responses.
type Mutator struct {
	secret []byte
}

// NewMutator needs a secret of at least 32 bytes. Without the secret,
// nobody can work out the canary for a given client, or the other way round.
func NewMutator(secret []byte) (*Mutator, error) {
	if len(secret) < 32 {
		return nil, errors.New("deception: secret must be at least 32 bytes")
	}
	return &Mutator{secret: slices.Clone(secret)}, nil
}

// Result is what Mutate produces.
type Result struct {
	Body []byte

	// Canaries lists the canary values placed in the body, if any.
	Canaries []string
}

// Mutate returns a fake version of body for the given client. The body
// must be JSON. The route is part of the seed, so different endpoints get
// different changes.
func (m *Mutator) Mutate(body []byte, clientID, route string) (*Result, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	// UseNumber keeps 42 as 42 instead of turning it into 42.0.
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("deception: body is not JSON: %w", err)
	}
	if dec.More() {
		return nil, errors.New("deception: body has more than one JSON value")
	}

	w := &walker{
		rng:    m.rng(clientID, route),
		canary: m.Canary(clientID),
	}
	doc = w.value(doc, "")

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	// Match the original's trailing newline, or lack of one.
	out := buf.Bytes()
	if !bytes.HasSuffix(body, []byte("\n")) {
		out = bytes.TrimSuffix(out, []byte("\n"))
	}
	return &Result{Body: out, Canaries: w.placed}, nil
}

// Canary returns the canary number for a client. It is nine digits, which
// looks like an ordinary database id.
func (m *Mutator) Canary(clientID string) int64 {
	sum := m.mac("canary", clientID)
	return 100_000_000 + int64(binary.BigEndian.Uint64(sum[:8])%900_000_000)
}

func (m *Mutator) rng(clientID, route string) *rand.Rand {
	sum := m.mac("seed", clientID, route)
	// A seeded generator is what we want here: the same client must get
	// the same fake values every time. This is not used for security.
	return rand.New(rand.NewPCG( //nolint:gosec // deterministic on purpose
		binary.BigEndian.Uint64(sum[:8]),
		binary.BigEndian.Uint64(sum[8:16]),
	))
}

func (m *Mutator) mac(parts ...string) []byte {
	h := hmac.New(sha256.New, m.secret)
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return h.Sum(nil)
}

// walker visits every value in the document.
type walker struct {
	rng    *rand.Rand
	canary int64
	placed []string
}

func (w *walker) value(v any, key string) any {
	switch t := v.(type) {
	case map[string]any:
		// Visit keys in a fixed order so the random stream, and so the
		// output, is the same every time.
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			t[k] = w.value(t[k], k)
		}
		return t
	case []any:
		for i := range t {
			t[i] = w.value(t[i], key)
		}
		return w.maybeAddCanary(t)
	case json.Number:
		if isIdentifier(key) || isStructural(key) {
			return t
		}
		return w.number(t)
	default:
		// Strings, booleans and nulls stay as they are. Changing text is
		// far more likely to look wrong than changing a number.
		return v
	}
}

// number nudges a value by up to 15 percent, keeping its sign, whether it
// is a whole number, and how many decimal places it had.
func (w *walker) number(n json.Number) json.Number {
	s := n.String()
	factor := 0.85 + w.rng.Float64()*0.30

	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		if i == 0 {
			return n
		}
		out := int64(math.Round(float64(i) * factor))
		if out == 0 {
			out = i
		}
		return json.Number(strconv.FormatInt(out, 10))
	}

	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) || strings.ContainsAny(s, "eE") {
		return n
	}
	places := 0
	if dot := strings.IndexByte(s, '.'); dot >= 0 {
		places = len(s) - dot - 1
	}
	return json.Number(strconv.FormatFloat(f*factor, 'f', places, 64))
}

// maybeAddCanary adds one copy of a record from a list of records, with
// its id swapped for the canary. Only the first list in a response gets
// one, and only if its records have an id field we can recognise.
func (w *walker) maybeAddCanary(list []any) []any {
	if len(w.placed) > 0 || len(list) == 0 {
		return list
	}
	src, ok := list[w.rng.IntN(len(list))].(map[string]any)
	if !ok {
		return list
	}
	idKey, idVal := findID(src)
	if idKey == "" {
		return list
	}

	clone := deepCopy(src).(map[string]any)
	var token string
	switch v := idVal.(type) {
	case json.Number:
		token = strconv.FormatInt(w.canary, 10)
		clone[idKey] = json.Number(token)
	case string:
		token = canaryString(v, w.canary)
		clone[idKey] = token
	default:
		return list
	}
	w.placed = append(w.placed, token)

	at := w.rng.IntN(len(list) + 1)
	return slices.Insert(list, at, any(clone))
}

// findID picks the field that most looks like the record's id.
func findID(m map[string]any) (string, any) {
	for _, k := range []string{"id", "ID", "Id", "uuid", "_id"} {
		if v, ok := m[k]; ok {
			return k, v
		}
	}
	return "", nil
}

// canaryString makes a string id in the same style as the original: hex
// stays hex, and the length is kept when it can be.
func canaryString(orig string, canary int64) string {
	sum := sha256.Sum256([]byte(strconv.FormatInt(canary, 10)))
	hexed := hex.EncodeToString(sum[:])
	n := len(orig)
	if n < 8 || n > len(hexed) {
		n = 16
	}
	if looksLikeUUID(orig) {
		return hexed[0:8] + "-" + hexed[8:12] + "-4" + hexed[13:16] + "-a" + hexed[17:20] + "-" + hexed[20:32]
	}
	return hexed[:n]
}

func looksLikeUUID(s string) bool {
	return len(s) == 36 && s[8] == '-' && s[13] == '-' && s[18] == '-' && s[23] == '-'
}

// isIdentifier reports whether a key names an id. Ids must not change, or
// a scraper following links from one page to the next would hit 404s and
// realise something is wrong.
func isIdentifier(key string) bool {
	k := strings.ToLower(key)
	if k == "id" || k == "uuid" || strings.HasSuffix(k, "_id") || strings.HasSuffix(k, "-id") {
		return true
	}
	// camelCase names such as productId.
	return len(key) > 2 && strings.HasSuffix(key, "Id")
}

// isStructural reports whether a key describes the response itself, such
// as paging, rather than the data. Changing those breaks clients.
func isStructural(key string) bool {
	switch strings.ToLower(key) {
	case "page", "per_page", "page_size", "limit", "offset", "total", "count", "total_count", "next", "prev", "version":
		return true
	}
	return false
}

func deepCopy(v any) any {
	switch t := v.(type) {
	case map[string]any:
		c := make(map[string]any, len(t))
		for k, val := range t {
			c[k] = deepCopy(val)
		}
		return c
	case []any:
		c := make([]any, len(t))
		for i, val := range t {
			c[i] = deepCopy(val)
		}
		return c
	default:
		return v
	}
}

// LooksLikeCanary reports whether s has the shape of a canary id this
// package makes: nine digits, lowercase hex of 8 to 64 characters, or a
// version 4 UUID. Most real ids pass too; it only narrows down which ids
// are worth checking with the registry.
func LooksLikeCanary(s string) bool {
	switch {
	case len(s) == 9:
		if s[0] >= '1' && s[0] <= '9' && allIn(s, "0123456789") {
			return true
		}
	case looksLikeUUID(s):
		return s[14] == '4' && s[19] == 'a' && allIn(strings.ReplaceAll(s, "-", ""), hexDigits)
	}
	return len(s) >= 8 && len(s) <= 64 && allIn(s, hexDigits)
}

const hexDigits = "0123456789abcdef"

func allIn(s, set string) bool {
	for i := range len(s) {
		if strings.IndexByte(set, s[i]) < 0 {
			return false
		}
	}
	return true
}
