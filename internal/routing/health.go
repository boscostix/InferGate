package routing

import (
	"context"
	"time"

	"github.com/boscostix/InferGate/internal/provider"
)

// Monitor probes a provider until cancellation. At most one probe per
// provider runs at once, independently of inference and passive cooldowns.
func (r *Router) Monitor(ctx context.Context, p provider.Provider, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		check, cancel := context.WithTimeout(ctx, min(interval, 5*time.Second))
		err := p.HealthCheck(check)
		cancel()
		if ctx.Err() != nil {
			return
		}
		r.mu.Lock()
		r.state(p.Name()).Unhealthy = err != nil
		r.mu.Unlock()
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}
