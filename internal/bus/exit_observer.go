package bus

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

// DefaultSweepInterval is the fallback sweep period. Kernel notifications make
// notices for process-owned sessions immediate; the sweep covers sessions whose
// liveness is not a process (endpoint-based), notification failures and anything
// missed. The same period paces the check for watched chats whose newest turn
// ended with an error.
const DefaultSweepInterval = 5 * time.Minute

// observerStampName is touched by whichever server sweeps, so servers share one
// sweep per half interval instead of each sweeping on its own schedule.
const observerStampName = "watch-observer.stamp"

// failedTurnStampName is the stamp of the failed-turn check. It is not the exit
// stamp: a server that does not know the check refreshes the exit stamp and would
// keep the check from ever running.
const failedTurnStampName = "failed-turn-check.stamp"

// dirSettle coalesces a burst of directory events into one re-read.
const dirSettle = 50 * time.Millisecond

// ObserveExits delivers ended notices for watched sessions that exited without
// a SessionEnd hook (a kill or crash), until ctx is cancelled. Run it in its own
// goroutine; it never blocks the caller's tool calls. Failures are logged and
// skipped, and a panic stops only the observer. On each sweep tick it also starts
// the check for watched chats whose newest turn ended with an error, in a worker
// goroutine of its own, so this check does not run in the event loop.
//
// It keeps no timer faster than the sweep. Idle, with no watches, it is blocked
// on the kernel; with the platform's exit source unavailable it falls back to the
// sweep alone.
func (s *Service) ObserveExits(ctx context.Context, sweep time.Duration) {
	s.observeExits(ctx, sweep, procwatch.NewSource)
}

func (s *Service) observeExits(ctx context.Context, sweep time.Duration, open func() (procwatch.Source, error)) {
	defer func() {
		if recovered := recover(); recovered != nil {
			s.Store.logEvent(slog.LevelError, "watch.observer_panic", eventData{Err: errors.New("exit observer panicked")})
		}
	}()
	o := &exitObserver{
		service: s, root: filepath.Join(s.Store.dir, "watches"),
		procs: map[procwatch.Identity]struct{}{}, owners: map[procwatch.Identity][]string{},
	}
	checkCtx, stopCheck := context.WithCancel(ctx)
	defer func() {
		stopCheck() // The loop can also end by a panic while the server lives on.
		o.worker.Wait()
	}()
	// Ensure the directory exists so its creation of entries is observable.
	if err := privateDir(o.root); err != nil {
		s.Store.logEvent(slog.LevelDebug, "watch.observer_skipped", eventData{Err: err})
		o.rootUnusable = true
	}
	var events <-chan procwatch.Event
	if source, err := open(); err != nil {
		s.Store.logEvent(slog.LevelDebug, "watch.observer_sweep_only", eventData{Err: err})
	} else {
		o.source, o.ownedSource, events = source, source, source.Events()
		defer o.closeSource()
	}
	settle := time.NewTimer(time.Hour)
	settle.Stop()
	sweepTimer := time.NewTimer(jittered(sweep))
	defer sweepTimer.Stop()
	settling := false

	o.sync(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-events:
			switch event.Kind {
			case procwatch.ProcessExited:
				o.processExited(ctx, event.Process)
			case procwatch.DirectoryChanged:
				if !settling {
					settling = true
					settle.Reset(dirSettle)
				}
			case procwatch.SourceFailed:
				s.Store.logEvent(slog.LevelWarn, "watch.observer_source_failed", eventData{Err: errors.New("exit notification source failed")})
				o.source, events = nil, nil
			}
		case <-settle.C:
			settling = false
			o.sync(ctx)
		case <-sweepTimer.C:
			if s.Store.claimObservation(sweep, time.Now()) {
				o.sync(ctx)
			}
			startFailedTurnCheck(checkCtx, o, sweep)
			sweepTimer.Reset(jittered(sweep))
		}
	}
}

// jittered spreads servers started together: interval ±20%.
func jittered(interval time.Duration) time.Duration {
	return time.Duration(float64(interval) * (0.8 + 0.4*rand.Float64())) //nolint:gosec // G404: scheduling jitter, not security.
}

// exitObserver is owned by one goroutine; only the exit source is shared.
type exitObserver struct {
	service      *Service
	root         string
	rootUnusable bool
	source       procwatch.Source // Usable watcher; nil in sweep-only mode.
	ownedSource  procwatch.Source // Retains ownership after source failure until Close.
	procs        map[procwatch.Identity]struct{}
	owners       map[procwatch.Identity][]string // watched owner process -> targets it owns
	checking     atomic.Bool                     // The failed-turn worker is running.
	worker       sync.WaitGroup                  // The failed-turn worker.
}

// startFailedTurnCheck starts one worker goroutine for the failed-turn check,
// unless one is running or the watches folder is unusable, and returns at once.
// The worker does all the rest, including the lock of the stamp: it stops when
// no watch is alive in a plain watches folder (found without a lock), when ctx
// is over, or when another server checked within half an interval. It never remembers a chat that gave no answer, and it logs its errors
// and any panic; none of them reaches the observer.
func startFailedTurnCheck(ctx context.Context, o *exitObserver, sweep time.Duration) {
	s := o.service
	if o.rootUnusable || !o.checking.CompareAndSwap(false, true) {
		return
	}
	o.worker.Add(1)
	go func() {
		defer o.worker.Done()
		defer o.checking.Store(false)
		defer func() {
			if recovered := recover(); recovered != nil {
				s.Store.logEvent(slog.LevelError, "watch.observer_failed_turns_panic", eventData{Err: errors.New("failed-turn check panicked")})
			}
		}()
		if len(liveWatchTargets(s.Store, time.Now())) == 0 || !claimFailedTurnStamp(ctx, s.Store, sweep) {
			return
		}
		hard, delivery := noticeFailedTurnsWith(ctx, s, false)
		if err := errors.Join(hard, delivery); err != nil {
			s.Store.logEvent(slog.LevelWarn, "watch.observer_failed_turns", eventData{Err: err})
		}
	}()
}

// closeSource releases ownership even when notifications have failed.
func (o *exitObserver) closeSource() {
	if o.ownedSource == nil {
		return
	}
	_ = o.ownedSource.Close()
	o.source, o.ownedSource = nil, nil
	clear(o.procs)
	clear(o.owners)
}

// sync re-reads the watched targets without the journal lock, registers their
// owner processes and directories with the exit source, and notices targets that
// already look exited (a sweep, and the start-up check). It skips anything it
// cannot trust: non-canonical names, symlinks, unreadable, future-schema or
// unknown-adapter sessions. Prune reports unsupported session records.
//
// It works in this order: watch the root; if the
// root is missing or not a directory, reconcile with nothing wanted and stop; if
// it cannot be read, stop WITHOUT reconciling (characterized, not endorsed: the
// old registrations stay); scan the targets; reconcile; then send the notices.
func (o *exitObserver) sync(ctx context.Context) {
	o.watchRoot()
	info, err := os.Lstat(o.root)
	if err != nil || !info.IsDir() {
		o.reconcile(map[procwatch.Identity]struct{}{}, map[procwatch.Identity][]string{})
		return
	}
	entries, err := os.ReadDir(o.root)
	if err != nil {
		return
	}
	scan := o.scanWatchTargets(entries)
	o.reconcile(scan.wanted, scan.owners)
	o.noticeExited(ctx, scan.exited)
}

// watchRoot asks the exit source to watch the watches directory. A failure is
// only logged, and nothing is asked when the root was marked unusable.
func (o *exitObserver) watchRoot() {
	if o.source == nil || o.rootUnusable {
		return
	}
	if err := o.source.WatchDir(o.root); err != nil {
		o.service.Store.logEvent(slog.LevelDebug, "watch.observer_skipped", eventData{Err: err})
	}
}

// watchScan is what one pass over the watched targets found.
type watchScan struct {
	wanted map[procwatch.Identity]struct{} // owner processes to watch
	owners map[procwatch.Identity][]string // watched owner process -> targets it owns
	exited []string                        // targets that already look exited
}

// scanWatchTargets looks at every canonical target directory in entries.
func (o *exitObserver) scanWatchTargets(entries []os.DirEntry) watchScan {
	scan := watchScan{wanted: map[procwatch.Identity]struct{}{}, owners: map[procwatch.Identity][]string{}}
	for _, entry := range entries {
		id, ok := watchNameID(entry.Name())
		if !ok || !entry.Type().IsDir() {
			continue
		}
		o.scanWatchTarget(&scan, id, filepath.Join(o.root, entry.Name()))
	}
	return scan
}

// scanWatchTarget classifies one target directory: skipped, exited, or owned by
// a process to watch. The directory is registered with the exit source before it
// is read, so a watch added in between raises an event instead of being missed;
// that happens even if the directory turns out to be empty.
func (o *exitObserver) scanWatchTarget(scan *watchScan, id, dir string) {
	s := o.service
	if o.source != nil {
		if err := o.source.WatchDir(dir); err != nil {
			s.Store.logEvent(slog.LevelDebug, "watch.observer_skipped", eventData{Actor: id, Err: err})
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) == 0 {
		return
	}
	v, err := s.Store.session(id)
	if err != nil {
		s.Store.logEvent(slog.LevelDebug, "watch.observer_skipped", eventData{Actor: id, Err: err})
		return
	}
	if v.Retired || s.Store.sessionLiveness(v) == model.LivenessExited {
		scan.exited = append(scan.exited, id)
		return
	}
	if v.Owner != nil && v.Owner.PID > 1 {
		key := procwatch.Identity{PID: v.Owner.PID, Start: v.Owner.Start}
		scan.wanted[key] = struct{}{}
		scan.owners[key] = append(scan.owners[key], id)
	}
}

// noticeExited sends the ended notice of each target, and stops as soon as the
// context is done.
func (o *exitObserver) noticeExited(ctx context.Context, exited []string) {
	for _, id := range exited {
		if ctx.Err() != nil {
			return
		}
		o.notice(ctx, id)
	}
}

// reconcile makes the exit source watch exactly the wanted owner processes.
func (o *exitObserver) reconcile(wanted map[procwatch.Identity]struct{}, owners map[procwatch.Identity][]string) {
	o.owners = owners
	if o.source == nil {
		return
	}
	for key := range o.procs {
		if _, ok := wanted[key]; !ok {
			o.source.Unwatch(key)
			delete(o.procs, key)
		}
	}
	for key := range wanted {
		if _, ok := o.procs[key]; ok {
			continue
		}
		if err := o.source.WatchProcess(key); err != nil {
			// The sweep still covers this target.
			o.service.Store.logEvent(slog.LevelDebug, "watch.observer_skipped", eventData{Err: err})
			continue
		}
		o.procs[key] = struct{}{}
	}
}

// processExited handles a kernel exit event for one owner process. The decision
// is still made from the session record under the lock, so an adapter whose
// liveness is not simply "owner alive" keeps its own rule.
func (o *exitObserver) processExited(ctx context.Context, ref procwatch.Identity) {
	key := ref
	targets := o.owners[key]
	delete(o.owners, key)
	delete(o.procs, key)
	for _, id := range targets {
		o.notice(ctx, id)
	}
}

// notice repeats the exit decision under the journal lock, consumes the due
// watches and delivers their ended notices. Consumption removes the records, so
// several servers observing one exit never deliver twice.
func (o *exitObserver) notice(ctx context.Context, id string) {
	s := o.service
	subject, notices, err := s.consumeIfExited(id)
	if err != nil {
		s.Store.logEvent(slog.LevelDebug, "watch.observer_skipped", eventData{Actor: id, Err: err})
	}
	if len(notices) == 0 {
		return
	}
	s.Store.logEvent(slog.LevelInfo, "watch.exit_observed", eventData{Actor: subject.ID})
	if err := s.deliverNotices(ctx, notices, true); err != nil {
		s.Store.logEvent(slog.LevelWarn, "watch.observer_delivery_failed", eventData{Actor: subject.ID, Err: err})
	}
}

// consumeIfExited repeats the exit decision on a fresh read under the journal
// lock, so a session that re-registered since the scan is not reported as ended,
// and then claims its due watches. It returns the saved notices that are still
// to be delivered, also when a claim failed.
func (s *Service) consumeIfExited(id string) (model.Session, []reservedNotice, error) {
	var subject model.Session
	var notices []reservedNotice
	err := s.Store.locked(func() error {
		v, err := s.Store.session(id)
		if err != nil {
			return err
		}
		if !v.Retired && s.Store.sessionLiveness(v) != model.LivenessExited {
			return nil
		}
		subject = v
		_, err = s.Store.consumeWatchesLocked(id, time.Now(), endedClaim(s, v, &notices))
		return err
	})
	return subject, notices, err
}

// claimObservation reports whether this server should sweep now. A recent
// stamp suppresses duplicate sweeps; ordinary stamp IO failures still sweep.
func (s Store) claimObservation(interval time.Duration, now time.Time) bool {
	claimed := false
	err := s.locked(func() error {
		claimed = takeStamp(s, observerStampName, interval, now)
		return nil
	})
	return claimed || err != nil
}

// claimFailedTurnStamp is claimObservation for the failed-turn check. The wait
// for the lock can be long, so the stop of the observer and the time are looked
// at under the lock: a stopped server must not take a stamp for a check that it
// does not run, and a check that waited must see a stamp taken in the meantime.
func claimFailedTurnStamp(ctx context.Context, s Store, interval time.Duration) bool {
	claimed := false
	err := s.locked(func() error {
		claimed = !ended(ctx) && takeStamp(s, failedTurnStampName, interval, time.Now())
		return nil
	})
	return claimed || (err != nil && !ended(ctx))
}

// takeStamp takes the stamp of the given name at now and tells whether it did:
// not when it was taken less than half an interval before. An ordinary stamp IO
// failure still takes it, and a path that is not a regular file is not opened:
// opening a named pipe could block while the lock is held. Call it under the
// state lock.
func takeStamp(s Store, name string, interval time.Duration, now time.Time) bool {
	path := filepath.Join(s.dir, name)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return true
		}
		if age := now.Sub(info.ModTime()); age >= 0 && age < interval/2 {
			return false
		}
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600) //nolint:gosec // G304: fixed name in the private state directory.
	if err == nil {
		_ = file.Close()
		_ = os.Chtimes(path, now, now)
	}
	return true
}
