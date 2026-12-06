// Package controlplane is the service that owns the policy. Operators edit
// the policy through its API, it saves every version in Postgres, and it
// pushes each new version out to all the proxies within moments.
package controlplane

import (
	"context"
	"errors"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// ErrVersionConflict means someone else published a policy after the
// caller last read it. The caller should reload and try again.
var ErrVersionConflict = errors.New("policy was changed by someone else")

// Revision describes one published policy version.
type Revision struct {
	Version   int64     `json:"version"`
	Author    string    `json:"author"`
	CreatedAt time.Time `json:"created_at"`
}

// Store saves and loads policies.
type Store interface {
	// Latest returns the active policy. If nothing has been published yet
	// it returns an empty policy with version 0.
	Latest(ctx context.Context) (*policy.Policy, error)

	// Publish saves p as the next version. If baseVersion is not -1 and the
	// latest version is different, it returns ErrVersionConflict.
	Publish(ctx context.Context, p *policy.Policy, baseVersion int64, author string) (*policy.Policy, error)

	// Get returns one past version.
	Get(ctx context.Context, version int64) (*policy.Policy, error)

	// History lists recent versions, newest first.
	History(ctx context.Context, limit int) ([]Revision, error)
}

// ErrNotFound means the requested version does not exist.
var ErrNotFound = errors.New("policy version not found")

// AnyVersion tells Publish to skip the conflict check.
const AnyVersion int64 = -1
