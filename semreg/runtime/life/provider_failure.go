package life

import "context"

type providerMonitor struct {
	generation uint64
	cancel     context.CancelFunc
	done       chan struct{}
	reported   bool // read after done closes
}

// BindCorrelation is called after the manager admits this exact generation.
// A delayed binder must neither attach to its successor nor rearm a fence.
func (r *instanceRuntime) BindCorrelation(corr Correlation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.generation != corr.Generation || r.signal == nil {
		return
	}
	signal := r.signal
	r.signal = nil
	ctx, cancel := context.WithCancel(r.manager.ctx)
	monitor := &providerMonitor{generation: corr.Generation, cancel: cancel, done: make(chan struct{})}
	r.monitor = monitor
	go func() {
		defer close(monitor.done)
		defer cancel()
		select {
		case <-ctx.Done():
		case <-signal:
			if ctx.Err() == nil {
				reason := Reason{Code: ReasonProviderUnavailable}
				if policy := r.plan.RetryPolicy; policy.Budget > 0 || policy.Persistent.Enabled {
					reason = Reason{Code: ReasonDependencyUnavailable, Retryable: true}
				}
				monitor.reported = r.manager.ReportFailure(string(r.id), corr, Failure{Reason: reason})
			}
		}
	}()
}

func (r *instanceRuntime) cancelMonitoringLocked() {
	r.signal = nil
	if r.monitor != nil {
		r.monitor.cancel()
	}
}

// providerFailed distinguishes an admitted provider signal from a start
// failure that uses the same reason. The manager publishes before ReportFailure
// returns, so the observer waits for that call's result.
func (r *instanceRuntime) providerFailed(generation uint64) bool {
	r.mu.Lock()
	monitor := r.monitor
	r.mu.Unlock()
	if monitor == nil || monitor.generation != generation {
		return false
	}
	<-monitor.done
	return monitor.reported
}
