package bus

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/zalkilabs/zalki/internal/model"
)

// approvalQueue is the work on messages that wait for a session's permission
// prompt. It is a separate type so this work adds no methods to Store.
type approvalQueue struct{ store Store }

// approvals returns the approval queue work for s.
func approvals(s Store) approvalQueue { return approvalQueue{s} }

// approvalQueueCap bounds messages waiting on one session's permission prompt.
const approvalQueueCap = 8

// saveReservation writes the count before a held reservation so a crash cannot
// leave a durable held message with a zero count. The caller holds the lock.
func (q approvalQueue) saveReservation(msg model.Message) error {
	return saveReservationWith(q.store, msg, q.store.saveMessageRecord)
}

// saveReservationWith keeps the same writer protocol while allowing a private
// fault seam after real publication. Caller holds the journal lock.
func saveReservationWith(s Store, msg model.Message, write func(model.Message) error) error {
	held := msg.IsQueuedForApproval()
	if held {
		if err := approvals(s).rememberApprovalHold(msg.To, 1); err != nil {
			return err
		}
	}
	if err := write(msg); err != nil {
		if held {
			reconcileFailedApprovalReservation(s, msg.To)
		}
		return err
	}
	return nil
}

// A failed write can have published its entire batch or a replayable intent.
// Only completed recovery/durable absence and a complete readable inventory
// permit a downward recount. Unknown recovery/read results keep the increment.
func reconcileFailedApprovalReservation(s Store, actor string) {
	if err := recoverEventCommit(s); err != nil {
		return
	}
	counts, unreadable, err := approvals(s).approvalHolds()
	if err != nil || len(unreadable) != 0 {
		return
	}
	current, err := s.session(actor)
	if err != nil {
		return
	}
	_ = approvals(s).reconcileSessionHold(current, counts[actor], current.Retired, false, &PruneReport{})
}

// holdForApproval marks msg as waiting on the target's permission prompt.
// The caller holds the journal lock, then uses saveReservation to persist the
// matching held count and message.
func (q approvalQueue) holdForApproval(msg *model.Message) error {
	if err := q.approvalCapacity(msg.To); err != nil {
		return err
	}
	return msg.Hold()
}

// approvalCapacity checks before flood admission without changing message state.
func (q approvalQueue) approvalCapacity(targetID string) error {
	target, err := q.store.session(targetID)
	if err != nil {
		return err
	}
	if target.ApprovalHeld >= approvalQueueCap {
		return model.NewError(model.CodeUnavailable, "%s", fullQueueText(q.store, target))
	}
	return nil
}

// fullQueueScanLimit is the most open messages a refusal reads to find when the
// oldest held message started to wait. With more, the refusal names no time:
// a sender that keeps retrying must not make every refusal read every open
// message while the journal lock is held.
const fullQueueScanLimit = 128

// boundedOldestHold is oldestHold, but only when the journal has at most
// fullQueueScanLimit open messages; otherwise it returns "".
func boundedOldestHold(s Store, target string) string {
	names, err := markers(s).names()
	if err != nil || len(names) > fullQueueScanLimit {
		return ""
	}
	return oldestHold(s, target)
}

// fullQueueText tells the sender why the target takes no more messages: how
// many wait, for whom, and since when. The time is UTC, in the form the MCP
// layer shows as local time. The caller holds the journal lock.
func fullQueueText(s Store, target model.Session) string {
	named := []model.Session{target}
	s.nativeNames(named)
	who := named[0].Name
	if who == "" {
		who = target.ID
	}
	since := ""
	if oldest := boundedOldestHold(s, target.ID); oldest != "" {
		since = " (since " + oldest + ")"
	}
	return fmt.Sprintf("too many messages (%d) are waiting for %s's permission prompt%s. Ask its owner to answer the prompt, or send to another session.", target.ApprovalHeld, who, since)
}

// ApprovalHeld writers, all under the journal lock:
//   - rememberApprovalHold: +1 before a hold is written, and
//     the downward move of recountAfterScan.
//   - clearApprovalHeld: 0 after an approval scan that skipped no file.
//   - register: a new generation carries heldAfterScan(prior, settled, skipped).
//   - reconcileSessionHold (prune or recovered reservation failure): the exact
//     recount after a complete readable hold inventory.
//
// A scan that skipped files sets heldAfterScan(prior, processed, skipped).

// rememberApprovalHold moves the target's queued-message count by delta.
// The caller holds the journal lock. A positive delta is written before the
// message so a crash cannot leave a queued message with a zero count.
func (q approvalQueue) rememberApprovalHold(targetID string, delta int) error {
	if delta == 0 {
		return nil
	}
	current, err := q.store.session(targetID)
	if err != nil {
		return err
	}
	current.ApprovalHeld += delta
	if current.ApprovalHeld < 0 {
		current.ApprovalHeld = 0
	}
	return q.store.saveSession(current)
}

func (q approvalQueue) clearApprovalHeld(targetID string) error {
	current, err := q.store.session(targetID)
	if err != nil {
		return err
	}
	if current.ApprovalHeld == 0 {
		return nil
	}
	current.ApprovalHeld = 0
	return q.store.saveSession(current)
}

// queuedApprovals returns approval-blocked messages for target in send order
// and the files it skipped, so a caller can report them and keep its count.
// The caller holds the journal lock.
func (q approvalQueue) queuedApprovals(target string) ([]model.Message, skippedMessages, error) {
	queued := []model.Message{}
	skipped, err := markers(q.store).eachReadable(func(msg model.Message) error {
		if msg.To == target && msg.IsQueuedForApproval() {
			queued = append(queued, msg)
		}
		return nil
	})
	if err != nil {
		return nil, skipped, err
	}
	sort.Slice(queued, func(i, j int) bool {
		if queued[i].CreatedAt == queued[j].CreatedAt {
			return queued[i].ID < queued[j].ID
		}
		return queued[i].CreatedAt < queued[j].CreatedAt
	})
	return queued, skipped, nil
}

func (q approvalQueue) settleQueued(msg model.Message, reason string) error {
	current, err := q.store.message(msg.ID)
	if err != nil {
		return err
	}
	if !current.IsQueuedForApproval() {
		return nil
	}
	if err := current.SettleNotSent(model.CodeUnavailable, reason); err != nil {
		return err
	}
	return q.store.saveMessage(current)
}

// approvalHolds counts messages this build queued, one pass over the journal.
// The caller holds the journal lock. Legacy approval refusals are not counted.
// Unreadable files are returned by id so prune can report them and continue.
func (q approvalQueue) approvalHolds() (map[string]int, []string, error) {
	counts := map[string]int{}
	unreadable := []string{}
	if err := q.store.eachMessage(func(id string, msg model.Message, readErr error) error {
		if readErr != nil {
			unreadable = append(unreadable, id)
		} else if msg.IsQueuedForApproval() {
			counts[msg.To]++
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	sort.Strings(unreadable)
	return counts, unreadable, nil
}

// reconcileApprovalHolds repairs stored counts from the message journal
// and settles queued messages for retired or missing targets.
// The caller holds the journal lock. Decisions are reported in this order:
// unreadable messages, sessions in scan order, then targets with no session
// record in ID order. Each decision is reported before a dry run stops.
func (q approvalQueue) reconcileApprovalHolds(dryRun bool, report *PruneReport, retiring map[string]bool) error {
	counts, unreadable, err := q.approvalHolds()
	if err != nil {
		return err
	}
	for _, id := range unreadable {
		report.Sessions = append(report.Sessions, PruneItem{ID: id, Reason: "message_unreadable"})
	}
	sessions, issues, err := q.store.scanSessions()
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, issue := range issues {
		seen[issue.ID] = true
	}
	for _, v := range sessions {
		seen[v.ID] = true
		if err := q.reconcileSessionHold(v, counts[v.ID], v.Retired || retiring[v.ID], dryRun, report); err != nil {
			return err
		}
	}
	return q.settleMissingTargets(counts, seen, dryRun, report)
}

// reconcileSessionHold applies a pure count decision under the caller's lock.
// Report before a dry-run return; settle before reloading and clearing the count.
func (q approvalQueue) reconcileSessionHold(v model.Session, count int, retired, dryRun bool, report *PruneReport) error {
	decision := model.DecideApprovalHold(v.ApprovalHeld, count, retired)
	if decision.Reason == "" {
		return nil
	}
	report.Sessions = append(report.Sessions, PruneItem{ID: v.ID, Reason: decision.Reason})
	if dryRun {
		return nil
	}
	if decision.SettleQueue {
		if err := q.settleReadableApprovalQueue(v.ID, "destination has retired"); err != nil {
			return err
		}
	}
	if decision.ClearCount {
		return q.clearApprovalHeld(v.ID)
	}
	v.ApprovalHeld = count
	return q.store.saveSession(v)
}

// settleMissingTargets settles the queues of targets that have no session
// record, in ID order. The decision is reported before the dry-run check.
func (q approvalQueue) settleMissingTargets(counts map[string]int, seen map[string]bool, dryRun bool, report *PruneReport) error {
	missing := []string{}
	for id, count := range counts {
		if !seen[id] && count > 0 {
			missing = append(missing, id)
		}
	}
	sort.Strings(missing)
	for _, id := range missing {
		report.Sessions = append(report.Sessions, PruneItem{ID: id, Reason: "approval_settled"})
		if dryRun {
			continue
		}
		if err := q.settleReadableApprovalQueue(id, "destination has retired"); err != nil {
			return err
		}
	}
	return nil
}

// settleApprovalQueue ends actor's queued approvals for a new registration.
// One unreadable file must not fail SessionStart, so it is skipped and
// reported. It returns the count the new registration carries: holds that may
// sit in unreadable files, which a later hook settles once they can be read.
func (q approvalQueue) settleApprovalQueue(actor, reason string, held int) (int, error) {
	settled, skipped, err := q.settleApprovalQueueRead(actor, reason)
	skipped.report(q.store, actor)
	return heldAfterScan(held, settled, skipped.count), err
}

// settleReadableApprovalQueue settles queued messages and ignores files prune
// has already reported as unreadable, so one bad file cannot abort cleanup.
func (q approvalQueue) settleReadableApprovalQueue(actor, reason string) error {
	_, _, err := q.settleApprovalQueueRead(actor, reason)
	return err
}

// settleApprovalQueueRead settles every readable queued approval of actor and
// returns how many it settled and the files it could not read.
func (q approvalQueue) settleApprovalQueueRead(actor, reason string) (int, skippedMessages, error) {
	queued, skipped, err := q.queuedApprovals(actor)
	if err != nil {
		return 0, skipped, err
	}
	for i, msg := range queued {
		if err := q.settleQueued(msg, reason); err != nil {
			return i, skipped, err
		}
	}
	return len(queued), skipped, nil
}

type approvalResolution struct {
	jobs        []model.Message
	unreachable bool
}

// resolveApprovalQueue owns settlement/adoption under the journal lock.
// A hook poll preserves an outstanding approval count until the prompt resolves;
// lifecycle release also repairs an empty count while approval is still open.
func (q approvalQueue) resolveApprovalQueue(current model.Session, hookPoll bool) (approvalResolution, error) {
	reason := ""
	if current.Retired {
		reason = "destination has retired"
	} else if q.store.sessionLiveness(current) == model.LivenessExited {
		reason = "destination owner process has exited"
	}
	result := approvalResolution{unreachable: reason != ""}
	if current.ApprovalHeld == 0 || (hookPoll && reason == "" && current.State == model.StateApproval) {
		return result, nil
	}
	// Every lifecycle hook reaches this scan while approvals are held. One
	// unreadable file must not block it; see heldAfterScan for the count.
	queued, skipped, err := q.queuedApprovals(current.ID)
	if err != nil {
		return result, err
	}
	skipped.report(q.store, current.ID)
	if reason != "" {
		for _, msg := range queued {
			if err := q.settleQueued(msg, reason); err != nil {
				return result, err
			}
		}
	} else if len(queued) != 0 {
		if current.State == model.StateApproval {
			return result, nil
		}
		result.jobs, err = q.releaseReadyApprovals(current, queued)
		if err != nil {
			return result, err
		}
	}
	return result, recountAfterScan(q.store, current, len(queued), skipped.count)
}

// heldAfterScan is the queued-approval count after a scan that resolved
// processed readable holds (released or settled) and could not read skipped
// files. Only unreadable files can still hold approvals, so the count never
// exceeds skipped, and every resolved hold is subtracted, so it never grows.
// With nothing skipped it is 0, the exact count.
func heldAfterScan(prior, processed, skipped int) int {
	return min(max(0, prior-processed), skipped)
}

// recountAfterScan stores heldAfterScan for current under the caller's lock. A
// healthy scan clears the count as before; otherwise the count moves only down.
func recountAfterScan(s Store, current model.Session, processed, skipped int) error {
	if skipped == 0 {
		return approvals(s).clearApprovalHeld(current.ID)
	}
	return approvals(s).rememberApprovalHold(current.ID, heldAfterScan(current.ApprovalHeld, processed, skipped)-current.ApprovalHeld)
}

func (q approvalQueue) releaseReadyApprovals(current model.Session, queued []model.Message) ([]model.Message, error) {
	var jobs []model.Message
	next := model.StatusAttempting
	if current.Receive.HookDelivery {
		next = model.StatusPendingActivity
	}
	for _, msg := range queued {
		if msg.TargetGeneration != current.Generation {
			if err := q.settleQueued(msg, "destination registration changed before delivery"); err != nil {
				return nil, err
			}
			continue
		}
		if err := msg.ReleaseHeld(next); err != nil {
			return nil, err
		}
		if err := q.store.saveMessage(msg); err != nil {
			return nil, err
		}
		if !current.Receive.HookDelivery {
			jobs = append(jobs, msg)
		}
	}
	return jobs, nil
}

// releaseApprovalQueue delivers messages that were waiting for actor's
// permission prompt. It runs after the hook has recorded the new session
// state. Retired and exited sessions end those messages as not sent.
func (s *Service) releaseApprovalQueue(ctx context.Context, actor string, fences ...sessionFence) error {
	var jobs []model.Message
	var target model.Session
	err := s.Store.locked(func() error {
		current, err := sessionUnderFence(s.Store, actor, fences...)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		target = current
		resolved, err := approvals(s.Store).resolveApprovalQueue(current, false)
		jobs = resolved.jobs
		return err
	})
	if err != nil || len(jobs) == 0 {
		return err
	}
	var first error
	for _, msg := range jobs {
		if _, err := s.deliverReserved(ctx, msg, target); err != nil && first == nil {
			first = err
		}
	}
	return first
}
