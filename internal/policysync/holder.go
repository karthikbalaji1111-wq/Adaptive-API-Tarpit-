// Package policysync keeps a proxy's copy of the policy up to date.
//
// The proxy reads the current policy on every request, while updates arrive
// rarely. So the policy lives behind an atomic pointer: readers never wait,
// and an update is a single pointer swap.
package policysync

import (
	"sync/atomic"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// Holder stores the active policy engine.
type Holder struct {
	engine   atomic.Pointer[policy.Engine]
	onChange func(*policy.Engine)
}

// NewHolder starts with the given engine. Pass an engine compiled from an
// empty policy if there is nothing better yet.
func NewHolder(initial *policy.Engine) *Holder {
	h := &Holder{}
	h.engine.Store(initial)
	return h
}

// OnChange registers a function called after each successful swap. It is
// meant for metrics and logs, and must be set before the holder is shared.
func (h *Holder) OnChange(fn func(*policy.Engine)) { h.onChange = fn }

// Current returns the engine to use for a request.
func (h *Holder) Current() *policy.Engine { return h.engine.Load() }

// Swap installs a new engine if it is newer than the current one, and
// reports whether it did. Older versions are ignored so that a slow reply
// can never roll a proxy back.
func (h *Holder) Swap(next *policy.Engine) bool {
	for {
		cur := h.engine.Load()
		if cur != nil && next.Version() <= cur.Version() {
			return false
		}
		if h.engine.CompareAndSwap(cur, next) {
			if h.onChange != nil {
				h.onChange(next)
			}
			return true
		}
	}
}
