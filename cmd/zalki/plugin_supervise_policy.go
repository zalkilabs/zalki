package main

import (
	"time"

	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

// startedRunState records the owned host and its first banner intent together.
func startedRunState(run pluginRunState, key bindingKey, controller string, pid int, fingerprint string, banners bool) (pluginRunState, bool) {
	run.Installation, run.Epoch, run.Revision = key.id, key.epoch, key.revision
	run.ControllerInstance = controller
	run.State, run.PID, run.PluginPID, run.NextRetryAt = runStarting, pid, 0, nil
	run.HostStart = fingerprint
	queued := banners && !run.Notified
	if queued {
		run.Notified, run.NotificationState, run.NotificationReason = true, notifyQueued, ""
	}
	return run, queued
}

// restartedRunState resets failures for an already-validated restart request.
func restartedRunState(run pluginRunState, seq uint64, now time.Time) pluginRunState {
	run.RestartSeq, run.Restarts, run.BackoffStep, run.NextRetryAt = seq, nil, 0, nil
	if run.State == runCrashed || run.State == runBackoff {
		run.State = runStopped
	}
	run.setReason(now, "restart_requested")
	return run
}

// endedFor compares a readable record with the binding a host ran for.
func endedFor(snap pluginfeed.PluginFeedStatus, ran bindingKey) string {
	switch {
	case snap.ID == "" || !snap.Enabled:
		return "disabled"
	case (bindingKey{snap.ID, snap.Epoch, snap.Revision}) != ran:
		return "binding_changed"
	}
	return ""
}

// nextRetry is the wait until the earliest backoff deadline, at most one poll.
func (s *supervisor) nextRetry() time.Duration {
	wait := supervisePoll
	for _, p := range s.plugins {
		if p.host == nil && p.run.State == runBackoff && !p.retryAt.IsZero() {
			wait = min(wait, max(0, p.retryAt.Sub(s.now())))
		}
	}
	return wait
}

// due is startDue on the live monotonic retry anchor. A deadline read from
// disk (recovery) is clamped to the longest backoff, so a wall-clock jump
// can neither skip a wait nor stretch it past one step.
func (s *supervisor) due(p *supervised) bool {
	now := s.now()
	if p.run.State != runBackoff {
		return p.run.startDue(now)
	}
	if p.retryAt.IsZero() {
		wait := backoffSteps[len(backoffSteps)-1]
		if p.run.NextRetryAt != nil {
			wait = min(max(0, p.run.NextRetryAt.Sub(now)), wait)
		}
		p.retryAt = now.Add(wait)
	}
	return !now.Before(p.retryAt)
}

// fail counts one failure and anchors its retry on the monotonic clock.
func (s *supervisor) fail(p *supervised, now time.Time, reason string) {
	p.run.recordFailure(now, reason)
	p.retryAt = time.Time{}
	if p.run.NextRetryAt != nil {
		p.retryAt = now.Add(p.run.NextRetryAt.Sub(now))
	}
}

// wait delays the next start for a cause outside the plugin, anchored on
// the monotonic clock like a failure, without counting one.
func (s *supervisor) wait(p *supervised, now time.Time, reason string) {
	p.run.recordWaiting(now, reason)
	p.retryAt = now.Add(p.run.NextRetryAt.Sub(now))
}

// noteHealthy resets the backoff after ten continuously observed healthy
// minutes on the live monotonic anchor; a handshake alone does not.
func (p *supervised) noteHealthy(now time.Time) bool {
	if p.run.State != runRunning || p.since.IsZero() || p.run.BackoffStep == 0 || now.Sub(p.since) < healthyReset {
		return false
	}
	p.run.BackoffStep = 0
	return true
}
