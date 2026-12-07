package life

import "context"

type providerMonitor struct {
	generation uint64
	cancel     context.CancelFunc
	done       chan struct{}
	// reported and withdrawErr are read after done closes.
	reported    bool
	withdrawErr error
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
	publication := r.corr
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
				if monitor.reported && reason.Retryable {
					// Replace waits for this monitor in Stop before reopening a session.
					ctx, cancel := context.WithTimeout(r.manager.ctx, r.manager.lateRetireTimeout)
					monitor.withdrawErr = r.pub.Withdraw(ctx, publication)
					cancel()
				}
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

// reportedProviderFailure distinguishes an admitted provider signal from a start
// failure. The manager publishes before ReportFailure returns, so the observer
// waits for confirmation and for any withdrawal attempted by the monitor.
func (r *instanceRuntime) reportedProviderFailure(generation uint64) *providerMonitor {
	r.mu.Lock()
	monitor := r.monitor
	r.mu.Unlock()
	if monitor == nil || monitor.generation != generation {
		return nil
	}
	<-monitor.done
	if !monitor.reported {
		return nil
	}
	return monitor
}
