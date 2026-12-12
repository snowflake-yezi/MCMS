package receive

import (
	"context"
	"net/http"
	"time"

	"mcms/internal/domain"
)

func (api *API) adminRuntime(w http.ResponseWriter, r *http.Request) {
	if api.Integrations == nil {
		fail(w, 503, "数据库尚未就绪")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	hooks, db, err := api.Integrations.RuntimeStats(ctx)
	if err != nil {
		fail(w, 503, "无法读取数据库运行状态")
		return
	}
	var usage domain.UsageSnapshot
	if api.Directory != nil {
		usage = api.Directory.UsageSnapshot()
	}
	api.events.mu.Lock()
	active, dropped := len(api.events.subscribers), api.events.dropped
	api.events.mu.Unlock()
	answer(w, 200, map[string]any{
		"scheduler": api.scheduler.Snapshot(), "usageRefresh": usage, "webhooks": hooks, "database": db,
		"rules": map[string]any{"queued": len(api.rules.queue), "dropped": api.rules.dropped.Load(), "executed": api.rules.executed.Load(), "errors": api.rules.errors.Load()},
		"sse":   map[string]any{"activeConnections": active, "droppedEvents": dropped},
	})
}
