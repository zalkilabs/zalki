package bus

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestCorrectionFinalVerifiedArrivalScanFailureKeepsGuard(t *testing.T) {
	b := newAdmissionBed(t)
	next := admissionTestSession()
	next.NativeConfigDir = ""
	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), next.NativeID, &b.owner)
	owner, err := b.store.observeAdmissionOwner(next)
	if err != nil || !sameAdmissionOwner(owner, &b.owner) {
		t.Fatal("fixture did not supply verified fresh ownership", err)
	}
	dir := filepath.Join(b.store.dir, "sessions")
	correctionSetMode(t, dir, 0100)
	err = b.store.locked(func() error {
		_, err := prepareRegistrationAdmission(b.store, &next, model.Session{}, false)
		return err
	})
	requireAdmissionRefusal(t, err)
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	correctionAssertHeld(t, b, b.chat)
}
func TestCorrectionFinalNormalResumeKeepsIndependentChatAvailable(t *testing.T) {
	for _, hook := range []bool{false, true} {
		t.Run(map[bool]string{false: "load", true: "hook"}[hook], func(t *testing.T) { runCorrectionNormalResume(t, hook) })
	}
}
func runCorrectionNormalResume(t *testing.T, hook bool) {
	t.Helper()
	b := newAdmissionBed(t)
	_, third := startChild(t)
	independent, _ := b.addChat(t, &third)
	next := correctionOtherOwner(t)
	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), b.chat.NativeID, &next)
	change := registrationChange{rule: keepWithCredential, owner: &next}
	var err error
	if hook {
		err = b.store.rememberOwner(b.chat.ID, "grok", true)
	} else {
		var preserved bool
		_, _, preserved, err = registerSessionWith(b.store, "grok", b.chat.NativeID, b.chat.CWD, nil, change, agent.HookInput{Event: "SessionStart", Source: "load"})
		if !preserved {
			t.Fatal("normal resume lost its registration", err)
		}
	}
	if err != nil {
		t.Fatal("normal resume failed", err)
	}
	_, err = b.service.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: independent.ID, MessageID: newID(), Body: "independent chat across normal resume"})
	if err != nil {
		t.Fatal("normal resume held a proven independent process", err)
	}
}
func TestCorrectionFinalPromptDeliversAcceptedWorkAfterObservationFreeReadError(t *testing.T) {
	b := newAdmissionBed(t)
	if err := b.store.Update(b.chat.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	accepted, err := b.send(t, newID(), "accepted-before-native-read-error")
	if err != nil {
		t.Fatal(err)
	}
	correctionScriptOwner(t, &b, func(string) (*model.ProcessRef, error) { return nil, os.ErrPermission })
	t.Setenv("GROK_SESSION_ID", b.chat.NativeID)
	t.Setenv("GROK_HOOK_EVENT", "user_prompt_submit")
	hook := `{"hook_event_name":"UserPromptSubmit","session_id":"` + b.chat.NativeID + `","cwd":"/fixture","prompt":"continue"}`
	var output bytes.Buffer
	if err := b.service.Hook(t.Context(), "grok", strings.NewReader(hook), &output); err != nil {
		t.Fatal("ordinary prompt was skipped", err)
	}
	current := mustSession(t, b.store, b.chat.ID)
	saved, err := b.store.message(accepted.ID)
	if err != nil || current.State != model.StateBusy || current.ApprovalHeld != 0 || saved.Status == model.StatusApprovalBlocked {
		t.Fatal("prompt skipped ordinary state/approval handoff", current.State, current.ApprovalHeld, saved.Status, err)
	}
	// Grok supplies bodies after a tool, not in the prompt hook reply itself.
	// Exercise that actual output after the prompt released the accepted work.
	t.Setenv("GROK_HOOK_EVENT", "post_tool_use")
	tool := `{"hook_event_name":"PostToolUse","session_id":"` + b.chat.NativeID + `","cwd":"/fixture","tool_name":"Read"}`
	if err := b.service.Hook(t.Context(), "grok", strings.NewReader(tool), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), accepted.Body) {
		t.Fatal("accepted body missed real post-tool handoff", output.String())
	}
}

type correctionInterruptedOperation struct {
	bed     admissionBed
	peer    model.Session
	key     string
	current model.Session
	record  admissionRecord
	prior   admissionRecord
}

func correctionPublishedOperation(t *testing.T, kind, stage string) correctionInterruptedOperation {
	t.Helper()
	b := newAdmissionBed(t)
	_, third := startChild(t)
	peer, key := b.addChat(t, &third)
	files := admissionFilesFor(b.store)
	next := b.chat
	next.NativeID, next.Generation, next.KeyHash = newID(), newID(), admissionDigest([]byte(newID()))
	next.ID = "grok:" + next.NativeID
	next.Owner, next.Listener = &b.owner, nil
	next.State = model.StateReady
	var r admissionRecord
	prior, err := files.read(admissionSubjectOf(b.chat))
	if err != nil {
		t.Fatal(err)
	}
	err = b.store.locked(func() error {
		v, err := reconcileAdmissionLocked(b.store)
		if err != nil {
			return err
		}
		switch kind {
		case "arrival":
			peers, all := registrationAdmissionPeers(v, next, model.Session{}, false)
			r, err = prepareAdmissionArrivalLocked(files, next, peers, all, v.head, admissionBuild())
		case "owner-attachment":
			next = b.chat
			owner := correctionOtherOwner(t)
			next.Owner = &owner
			prior, readErr := files.read(admissionSubjectOf(b.chat))
			if readErr != nil {
				return readErr
			}
			peers, _ := registrationAdmissionPeers(v, next, b.chat, true)
			r, err = prepareAdmissionOwnerLocked(files, captureAdmissionActivity(b.chat, prior.Barrier), b.chat, next, peers, v.head)
		default:
			next = b.chat
			owner := correctionOtherOwner(t)
			next.Owner = &owner
			change := admissionOwnerChange{admissionSubjectOf(next), b.chat.Owner, next.Owner, false}
			peers, all := registrationAdmissionPeers(v, next, b.chat, true)
			r, err = prepareAdmissionObservationLocked(files, change, peers, all, v.head)
		}
		if err != nil {
			return err
		}
		if err := protectAdmissionPeersLocked(files, r.Subject, admissionBuild()); err != nil {
			return err
		}
		if kind != "uncertainty" && (stage == "unpublished" || stage == "pointer-before-prepare") {
			return nil
		}
		if kind == "arrival" {
			return saveSessionFor(b.store, next, model.CauseRegister)
		}
		return b.store.saveSession(next)
	})
	if err != nil {
		t.Fatal(err)
	}
	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), next.NativeID, next.Owner)
	return correctionInterruptedOperation{b, peer, key, next, r, prior}
}
func TestCorrectionFinalEveryInterruptedOperationCompletesThenNormalUse(t *testing.T) {
	for _, kind := range []string{"arrival", "owner-attachment", "uncertainty"} {
		for _, stage := range []string{"pointer-before-prepare", "narrow-published", "unresolved", "protecting-widened", "partial-holds", "completion-before-peer", "recovery-before-peer", "widen-before-rename", "terminal-before-unlink", "abandoned-before-unlink", "unpublished"} {
			t.Run(kind+"/"+stage, func(t *testing.T) { runCorrectionInterruptedOperation(t, kind, stage) })
		}
	}
}
func runCorrectionInterruptedOperation(t *testing.T, kind, stage string) {
	t.Helper()
	f := correctionPublishedOperation(t, kind, stage)
	prepareCorrectionOperationStop(t, f, stage)
	// A fresh Store has neither the failed writer nor a same-call narrowing token.
	fresh := &Service{Store: StoreAt(f.bed.store.dir, WithRegistry(f.bed.store.registry))}
	if err := fresh.ObserveActivity(f.peer.ID, f.key); err != nil {
		t.Fatal("one exact peer use did not recover", err)
	}
	files := admissionFilesFor(fresh.Store)
	pending, err := files.pending()
	if err != nil || len(pending) != 0 {
		t.Fatal("recovery left a pending obligation", err, len(pending))
	}
	r, err := files.read(admissionSubjectOf(f.peer))
	if err != nil || !admissionHasReceipt(r, f.record.Operation.Token) {
		t.Fatal("interrupted scope was not protected", err)
	}
	_, err = fresh.Send(t.Context(), SendRequest{Actor: f.bed.sender.ID, Capability: f.bed.senderKey, To: f.peer.ID, MessageID: newID(), Body: "normal use after one exact authentication"})
	if err != nil {
		t.Fatal(err)
	}
}
func prepareCorrectionOperationStop(t *testing.T, f correctionInterruptedOperation, stage string) {
	t.Helper()
	files := admissionFilesFor(f.bed.store)
	r := f.record
	switch stage {
	case "narrow-published":
		return
	case "unpublished":
		return
	case "pointer-before-prepare":
		restoreCorrectionOperationPreimage(t, f, files)
		return
	case "completion-before-peer":
		failCorrectionCompletionPeer(t, f, files)
		return
	case "widen-before-rename":
		writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), f.current.NativeID, f.peer.Owner)
		broken := files
		broken.replace = func(path string, data []byte) error {
			if filepath.Base(path) == r.Subject.filename() {
				return os.ErrPermission
			}
			return fsutil.WriteAtomic(path, data)
		}
		f.bed.store.admissionIO = &broken
		if _, err := widenPendingAdmissionGuard(broken); err == nil {
			t.Fatal("canonical widen failure not reached")
		}
		return
	}
	r.Operation.ScopeAll, r.Operation.Phase = true, "unresolved"
	if err := files.write(r); err != nil {
		t.Fatal(err)
	}
	if stage == "unresolved" {
		return
	}
	v, err := readAdmissionSnapshot(f.bed.store)
	if err != nil {
		t.Fatal(err)
	}
	if stage == "recovery-before-peer" {
		failCorrectionPeerProtection(t, f, files)
		return
	}
	r, err = captureWideAdmissionGuard(v, r)
	if err != nil {
		t.Fatal(err)
	}
	if stage == "protecting-widened" {
		return
	}
	finishCorrectionOperationStop(t, f, files, r, stage)
}
func restoreCorrectionOperationPreimage(t *testing.T, f correctionInterruptedOperation, files admissionFiles) {
	t.Helper()
	r := f.record
	p, err := files.readPending(r.Operation.Token)
	if err != nil {
		t.Fatal(err)
	}
	if p.Absent {
		dir, err := files.directory(false)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, r.Subject.filename())); err != nil {
			t.Fatal(err)
		}
	} else if err := files.writeNamed(r.Subject.filename(), f.prior); err != nil {
		t.Fatal(err)
	}

}

func failCorrectionCompletionPeer(t *testing.T, f correctionInterruptedOperation, files admissionFiles) {
	t.Helper()
	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), f.current.NativeID, f.peer.Owner)
	files.replace = func(path string, data []byte) error {
		if filepath.Base(path) == admissionSubjectOf(f.peer).filename() {
			return os.ErrPermission
		}
		return fsutil.WriteAtomic(path, data)
	}
	f.bed.store.admissionIO = &files
	var err error
	if f.record.Operation.Kind == "arrival" {
		plan := admissionRegistration{record: &f.record}
		err = completeRegistrationArrival(f.bed.store, f.current, plan)
	} else {
		err = observeAdmissionActivityLocked(f.bed.store, f.current)
	}
	if err == nil {
		t.Fatal("completion did not stop before added peer hold")
	}
}

func failCorrectionPeerProtection(t *testing.T, f correctionInterruptedOperation, files admissionFiles) {
	t.Helper()
	files.replace = func(path string, data []byte) error {
		if filepath.Base(path) == admissionSubjectOf(f.peer).filename() {
			return os.ErrPermission
		}
		return fsutil.WriteAtomic(path, data)
	}
	f.bed.store.admissionIO = &files
	if _, err := reconcileAdmissionLocked(f.bed.store); err == nil {
		t.Fatal("peer write cut not reached")
	}
}
func finishCorrectionOperationStop(t *testing.T, f correctionInterruptedOperation, files admissionFiles, r admissionRecord, stage string) {
	t.Helper()
	if stage == "partial-holds" {
		if err := applyAdmissionHoldLocked(files, admissionSubjectOf(f.bed.chat), f.bed.chat.Owner, r.Operation.Token, admissionBuild()); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := protectAdmissionPeersLocked(files, r.Subject, admissionBuild()); err != nil {
		t.Fatal(err)
	}
	files.remove = func(string) error { return os.ErrPermission }
	r.Operation.Phase = "complete"
	if stage == "abandoned-before-unlink" {
		r.Operation.Phase = "abandoned-unpublished"
		if r.Operation.Kind == "arrival" {
			r.Missing = true
		}
		path, err := f.bed.store.sessionPath(f.current.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if r.Operation.Kind == "arrival" && stage != "abandoned-before-unlink" {
		v, err := readAdmissionSnapshot(f.bed.store)
		if err != nil {
			t.Fatal(err)
		}
		at, found, err := admissionPublicationEvent(v, r)
		if err != nil || !found {
			t.Fatal("fixture publication missing", err)
		}
		r.Publication = &admissionPublication{Fingerprint: r.Operation.Proposal, At: at}
	}
	if r.Operation.Kind == "owner-attachment" {
		r.Owner = copyAdmissionOwner(f.current.Owner)
	}
	if err := files.write(r); err == nil {
		t.Fatal("terminal unlink cut not reached")
	}
}
