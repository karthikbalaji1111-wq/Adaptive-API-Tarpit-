package controlplane

import (
	"context"
	"sync"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// MemoryStore keeps policies in memory. It is meant for tests and quick
// local runs, since everything is lost on restart.
type MemoryStore struct {
	mu        sync.Mutex
	revisions []memRevision
}

type memRevision struct {
	meta   Revision
	policy policy.Policy
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore { return &MemoryStore{} }

// Latest implements Store.
func (s *MemoryStore) Latest(context.Context) (*policy.Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.revisions) == 0 {
		return &policy.Policy{Rules: []policy.Rule{}}, nil
	}
	p := s.revisions[len(s.revisions)-1].policy
	return &p, nil
}

// Get implements Store.
func (s *MemoryStore) Get(_ context.Context, version int64) (*policy.Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if version < 1 || version > int64(len(s.revisions)) {
		return nil, ErrNotFound
	}
	p := s.revisions[version-1].policy
	return &p, nil
}

// Publish implements Store.
func (s *MemoryStore) Publish(_ context.Context, p *policy.Policy, base int64, author string) (*policy.Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := int64(len(s.revisions))
	if base != AnyVersion && base != current {
		return nil, ErrVersionConflict
	}
	next := *p
	next.Version = current + 1
	s.revisions = append(s.revisions, memRevision{
		meta:   Revision{Version: next.Version, Author: author, CreatedAt: time.Now().UTC()},
		policy: next,
	})
	return &next, nil
}

// History implements Store.
func (s *MemoryStore) History(_ context.Context, limit int) ([]Revision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Revision, 0, min(limit, len(s.revisions)))
	for i := len(s.revisions) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, s.revisions[i].meta)
	}
	return out, nil
}
