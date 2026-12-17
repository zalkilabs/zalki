package bus

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

const (
	// noticeDeliverTotal is the time limit for delivering the notices of one sweep.
	// All notices are delivered at the same time, so each gets all of it.
	noticeDeliverTotal = 2 * time.Second
)

// watchedStaleBusy returns the sessions that a completion watch waits for, that
// show busy with no activity for turnAskAfter, and whose client can say that a
// turn failed. The watches are looked at without a lock; a finished watch leaves
// an empty folder behind, so without an unexpired watch file nothing else is read
// and no lock is taken. The claim checks everything again under the lock.
func watchedStaleBusy(s Store, now time.Time) []model.Session {
	targets := liveWatchTargets(s, now)
	if len(targets) == 0 {
		return nil
	}
	var found []model.Session
	_ = s.readLocked(func() error {
		for _, id := range targets {
			v, err := s.session(id)
			if err != nil || v.Retired || v.State != model.StateBusy || !canSayFailedTurn(s, v) {
				continue
			}
			if updated, err := time.Parse(time.RFC3339Nano, v.UpdatedAt); err != nil || now.Sub(updated) < turnAskAfter {
				continue
			}
			found = append(found, v)
		}
		return nil
	})
	return found
}

// liveWatchTargets returns the targets that have a watch that has not expired,
// without a lock.
func liveWatchTargets(s Store, now time.Time) []string {
	if !plainWatchRoot(s) {
		return nil
	}
	root := filepath.Join(s.dir, "watches")
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var targets []string
	for _, entry := range entries {
		if id, ok := watchNameID(entry.Name()); ok && entry.IsDir() && hasLiveWatch(filepath.Join(root, entry.Name()), id, now) {
			targets = append(targets, id)
		}
	}
	return targets
}

// plainWatchRoot tells whether the watches folder is a folder and not a link.
func plainWatchRoot(s Store) bool {
	info, err := os.Lstat(filepath.Join(s.dir, "watches"))
	return err == nil && info.IsDir()
}

// hasLiveWatch tells whether the directory holds a watch of the target that has not expired.
func hasLiveWatch(dir, target string, now time.Time) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		var watch Watch
		if entry.IsDir() || readRecord(filepath.Join(dir, entry.Name()), &watch, &watch.Schema) != nil {
			continue
		}
		if expires, err := time.Parse(time.RFC3339Nano, watch.ExpiresAt); err == nil && expires.After(now) && watch.Target == target {
			return true
		}
	}
	return false
}

// noticeFailedTurns delivers a notice for each completion watch whose chat shows
// busy with no activity for two minutes while its client says that the newest
// turn ended with an error after the last activity. Nothing else tells the
// watcher of such a chat. A watch made after the second of the failure
// stays armed, and so does one made after the question started. The question is
// asked without a lock. Then, under the lock, the chat must still be the one that
// was asked: same registration, busy, exactly the same last activity, and no held
// approval. The notices of all chats are saved and their watches removed first, as
// for any notice. Then they are delivered at the same time under one fresh time
// limit, so a slow watcher cannot use up the time of the others. Nothing is
// claimed when ctx is already over, nor when it ends while a claim waits for the
// lock. Nothing is stored about the chat. The first error is returned as hard,
// a failed delivery as delivery.
func noticeFailedTurns(ctx context.Context, s *Service) (hard, delivery error) {
	return noticeFailedTurnsWith(ctx, s, true)
}

// noticeFailedTurnsWith is noticeFailedTurns; remember says whether a chat that
// gave no answer is remembered for a while (see askFailedTurns).
func noticeFailedTurnsWith(ctx context.Context, s *Service, remember bool) (hard, delivery error) {
	if ended(ctx) {
		return nil, nil
	}
	now := time.Now()
	failed := askFailedTurns(ctx, s.Store, watchedStaleBusy(s.Store, now), now, remember)
	var notices []reservedNotice
	for _, f := range failed {
		if err := claimFailedTurn(ctx, s, f, now, &notices); err != nil {
			hard = errors.Join(hard, err)
		}
	}
	return hard, deliverTogether(ctx, s, notices)
}

// ended tells whether ctx is over.
func ended(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

// deliverTogether delivers the notices at the same time and returns the first
// failure. They are already saved and their watches removed, so they get a fresh
// time limit even if ctx ended meanwhile.
func deliverTogether(ctx context.Context, s *Service, notices []reservedNotice) error {
	if len(notices) == 0 {
		return nil
	}
	deliverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), noticeDeliverTotal)
	defer cancel()
	failures := make([]error, len(notices))
	var wait sync.WaitGroup
	for i, notice := range notices {
		wait.Add(1)
		go func() {
			defer wait.Done()
			defer func() {
				// A delivery hook that panics must not take a long-lived server down.
				if recovered := recover(); recovered != nil {
					failures[i] = errors.New("notice delivery panicked")
				}
			}()
			failures[i] = s.deliverNotices(deliverCtx, []reservedNotice{notice}, true)
		}()
	}
	wait.Wait()
	for _, err := range failures {
		if err != nil {
			return err
		}
	}
	return nil
}

// claimFailedTurn saves the notices of the watches that were armed by the end of
// the second of the failure, but not later than the moment the question started
// (the time of a failure may be a little ahead of this clock), and removes those
// watches. It does nothing when ctx is over, or when the chat is no longer the one
// that was asked.
func claimFailedTurn(ctx context.Context, s *Service, f failedTurn, askedAt time.Time, out *[]reservedNotice) error {
	cutoff := f.at.Add(time.Second - time.Nanosecond)
	if askedAt.Before(cutoff) {
		cutoff = askedAt
	}
	return s.Store.locked(func() error {
		v, err := s.Store.session(f.session.ID)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if v.Retired || v.State != model.StateBusy || v.ApprovalHeld != 0 || v.Generation != f.session.Generation || v.UpdatedAt != f.session.UpdatedAt {
			return nil
		}
		// The last step before the first write: waiting for the lock or reading
		// the state may have used up the time of the caller, and the watches
		// folder may have been replaced by a link.
		if ended(ctx) || !plainWatchRoot(s.Store) {
			return nil
		}
		claim := noticeClaim(s, func() (model.Session, error) { return v, nil },
			func(subject model.Session) string { return completionBody(subject, "failed", "") }, out)
		_, err = s.Store.consumeWatchesLocked(v.ID, cutoff, claim)
		return err
	})
}
