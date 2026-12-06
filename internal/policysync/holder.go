// Package policysync keeps a proxy's copy of the configuration up to date.
//
// The proxy reads the current configuration on every request, while
// updates arrive rarely. So it lives behind an atomic pointer: readers
// never wait, and an update is a single pointer swap.
package policysync

import (
	"sync/atomic"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/bundle"
)

// Holder stores the active compiled bundle.
type Holder struct {
	rt       atomic.Pointer[bundle.Runtime]
	onChange func(*bundle.Runtime)
}

// NewHolder starts with the given runtime. Pass bundle.Empty() if there is
// nothing better yet.
func NewHolder(initial *bundle.Runtime) *Holder {
	h := &Holder{}
	h.rt.Store(initial)
	return h
}

// OnChange registers a function called after each successful swap. It is
// meant for metrics and logs, and must be set before the holder is shared.
func (h *Holder) OnChange(fn func(*bundle.Runtime)) { h.onChange = fn }

// Current returns the runtime to use for a request.
func (h *Holder) Current() *bundle.Runtime { return h.rt.Load() }

// Swap installs a new runtime if it is newer than the current one, and
// reports whether it did. Older versions are ignored so that a slow reply
// can never roll a proxy back.
func (h *Holder) Swap(next *bundle.Runtime) bool {
	for {
		cur := h.rt.Load()
		if cur != nil && next.Version() <= cur.Version() {
			return false
		}
		if h.rt.CompareAndSwap(cur, next) {
			if h.onChange != nil {
				h.onChange(next)
			}
			return true
		}
	}
}
