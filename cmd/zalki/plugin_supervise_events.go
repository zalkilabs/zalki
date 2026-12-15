package main

import "context"

// runWithNotifier runs the controller and its banner worker. At the end the
// worker finishes its bounded child first; its last results are still saved.
func (s *supervisor) runWithNotifier(ctx context.Context) error {
	if s.notify == nil {
		return s.run(ctx)
	}
	s.offered = map[string]bool{}
	work, cancel := context.WithCancel(ctx)
	go s.notify.work(work)
	err := s.run(ctx)
	cancel()
	// Results are applied WHILE the worker ends, so a worker that is sending
	// one can always finish; then the rest is drained.
	for {
		select {
		case res := <-s.notify.results:
			s.applyNotify(res)
		case <-s.notify.done:
			for {
				select {
				case res := <-s.notify.results:
					s.applyNotify(res)
				default:
					return err
				}
			}
		}
	}
}

// handle applies one host event. Events from a host we already replaced
// or stopped are stale and ignored.
func (s *supervisor) handle(ev hostEvent) {
	p := s.plugins[ev.name]
	if p == nil || p.host != ev.host {
		return
	}
	if ev.frame == nil {
		s.finish(ev.name, p)
		return
	}
	switch {
	case ev.frame.Phase == "ready" && ev.frame.Installation == p.binding.id && ev.frame.Epoch == p.binding.epoch:
		p.since = s.now()
		now := p.since.UTC()
		p.run.State, p.run.Since, p.run.PluginPID = runRunning, &now, ev.frame.PluginPID
		if p.run.FirstStartedAt == nil {
			p.run.FirstStartedAt = &now
		}
		s.save(ev.name, p)
	case ev.frame.Phase == "stopped" && validReason(ev.frame.Reason):
		p.lastReason = ev.frame.Reason
	}
}

// pruneOffered keeps only the installations of the remaining entries, also
// for an empty listing: a replaced or removed UUID never comes back, so the
// set stays as small as the plugin list.
func (s *supervisor) pruneOffered() {
	current := map[string]bool{}
	for _, p := range s.plugins {
		current[p.run.Installation] = true
	}
	for id := range s.offered {
		if !current[id] {
			delete(s.offered, id)
		}
	}
}

func (s *supervisor) notifyResults() <-chan notifyResult {
	if s.notify == nil {
		return nil
	}
	return s.notify.results
}

// offerNotify offers a durable queued intent once per generation. A full
// queue leaves it queued; the next rescan offers it again.
func (s *supervisor) offerNotify(name string, p *supervised) {
	if s.offered[p.run.Installation] {
		return
	}
	if s.notify.offer(notifyIntent{name: name, installation: p.run.Installation}) {
		s.offered[p.run.Installation] = true
	}
}

// offerQueued is the fair rescan: it starts one name later each time.
func (s *supervisor) offerQueued(names []string) {
	if s.notify == nil || len(names) == 0 {
		return
	}
	s.rotate = (s.rotate + 1) % len(names)
	for i := range names {
		name := names[(s.rotate+i)%len(names)]
		if p := s.plugins[name]; p != nil && !p.unsaved && p.run.NotificationState == notifyQueued {
			s.offerNotify(name, p)
		}
	}
}

// applyNotify records a dispatch result for the installation it was for.
func (s *supervisor) applyNotify(res notifyResult) {
	p := s.plugins[res.name]
	if p == nil || p.run.Installation != res.installation || !p.run.Notified {
		return
	}
	p.run.NotificationState, p.run.NotificationReason = res.state, res.reason
	s.save(res.name, p)
}
