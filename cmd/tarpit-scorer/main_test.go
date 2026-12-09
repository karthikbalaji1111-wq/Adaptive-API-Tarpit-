package main

import (
	"strings"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/config"
)

func TestCheckScoring(t *testing.T) {
	const s, m = time.Second, time.Minute
	cases := []struct {
		interval, window, ttl time.Duration
		retention             int
		want                  string
	}{
		{10 * s, 10 * m, 15 * m, 30, ""},
		{0, 10 * m, 15 * m, 30, "TARPIT_SCORE_INTERVAL"},
		{10 * s, 5 * s, 15 * m, 30, "TARPIT_SCORE_WINDOW"},
		{10 * s, 10 * m, 10 * s, 30, "TARPIT_SCORE_TTL"},
		{10 * s, 10 * m, 15 * m, 0, "TARPIT_RETENTION_DAYS"},
	}
	for _, c := range cases {
		env := config.FromMap(nil)
		checkScoring(env, c.interval, c.window, c.ttl, c.retention)
		err := env.Err()
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%+v: %v", c, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%+v: got %v, want an error naming %s", c, err, c.want)
		}
	}
}
