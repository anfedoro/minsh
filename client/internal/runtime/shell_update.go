package runtime

import (
	"context"
	"sync/atomic"
	"time"

	"minsh/client/internal/paths"
	"minsh/client/internal/update"
)

// The reader admits one maintenance request per connection. A check can
// coexist with normal work. Installation reserves an idle host until restart.
type maintenance struct {
	session    update.Session
	active     atomic.Bool
	installing atomic.Bool
	plan       *update.Plan
}

func (m *maintenance) start(ctx context.Context, p paths.Paths, msg shellRequest, send func(any) error, cancel context.CancelFunc) {
	defer m.active.Store(false)
	work, stop := context.WithTimeout(ctx, 3*time.Minute)
	defer stop()
	status, target, plan := m.session.Run(work, p, msg.Target)
	err := send(map[string]any{"type": "client_update_result", "id": msg.ID, "status": status, "target": target})
	if plan == nil {
		m.installing.Store(false)
	} else if err != nil || ctx.Err() != nil {
		plan.Discard()
	} else {
		m.plan = plan
	}
	if err != nil || plan != nil {
		cancel()
	}
}
