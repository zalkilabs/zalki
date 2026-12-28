package bus

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

const (
	replacementsDir = "replacements"
	// maxReplacementFileBytes bounds one replacement record.
	maxReplacementFileBytes = 4 * 1024
	// maxReplacementChain is the most replacements that are followed from one chat.
	maxReplacementChain = 16
	// replacedReason is the reason a replaced chat is retired with.
	replacedReason = "replaced"
)

// replacedChat is one side of a replacement, as it was when the owner confirmed it.
type replacedChat struct {
	ID         string `json:"id"`
	Generation string `json:"generation"`
	Kind       string `json:"kind"`
	CWD        string `json:"cwd"`
	Name       string `json:"name"`
}

// replacement is the record that a chat was replaced by another one. It is kept
// in its own file, named after the old chat, so no session record changes. The
// file is the truth: retiring the old chat and settling its messages follow
// from it, and are done again if they were not finished. Zalki never deletes it.
type replacement struct {
	Schema int          `json:"schema"`
	Old    replacedChat `json:"old"`
	New    replacedChat `json:"new"`
	// Name is the name that now reaches the new chat. It can be empty.
	Name string `json:"name,omitempty"`
	At   string `json:"at"`
	// Proof is the way the owner confirmed: a label, never a secret.
	Proof string `json:"proof"`
}

// ReplaceChat describes one chat of a replacement, as the owner is shown it.
type ReplaceChat struct {
	ID, Kind, CWD, Name, State string
}

// ReplacePlan is what zalki replace would do now. The owner is shown it, and
// CommitReplace does it only if nothing it was built from has changed.
type ReplacePlan struct {
	// Done is true when the replacement is already recorded.
	Done bool
	// Name is the name that will reach the new chat. It can be empty.
	Name     string
	Old, New ReplaceChat
	asked    string
	facts    string
}

// replacedError is the refusal of a chat that was replaced. Nothing is recorded
// for it, and a reply to it does not acknowledge the message it answers.
type replacedError struct{ err error }

func (e replacedError) Error() string { return e.err.Error() }
func (e replacedError) Unwrap() error { return e.err }

func isReplacedRefusal(err error) bool {
	var refusal replacedError
	return errors.As(err, &refusal)
}

func replacementFile(s Store, id string) string {
	return filepath.Join(s.dir, replacementsDir, strings.ReplaceAll(id, ":", "_")+".json")
}

// readReplacement reads one record. A record that is not strict, has a wrong
// schema or a bad address or name, or lies in the file of another chat is refused.
func readReplacement(s Store, path string) (replacement, error) {
	var record replacement
	raw, err := statefile.ReadBytes(path, maxReplacementFileBytes)
	if err != nil {
		return record, err
	}
	if err := statefile.DecodeStrictRecordJSON(raw, &record); err != nil {
		return replacement{}, err
	}
	if record.Schema != recordSchema {
		return replacement{}, model.NewError(model.CodeUnsupportedSchema, "unsupported replacement schema %d", record.Schema)
	}
	if model.ValidateSessionAddress(record.Old.ID) != nil || model.ValidateSessionAddress(record.New.ID) != nil || record.Old.ID == record.New.ID ||
		(record.Name != "" && !model.ValidName(record.Name)) || replacementFile(s, record.Old.ID) != path {
		return replacement{}, model.NewError(model.CodeInvalidIdentity, "replacement record does not match its file")
	}
	return record, nil
}

// stateFolderState checks a folder of the state before anything is read from it.
// A folder that is not there is fine; a link, or a folder that is not private, is
// an error.
func stateFolderState(s Store, folder string) (missing bool, err error) {
	dir := filepath.Join(s.dir, folder)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	return false, fsutil.CheckPrivateDir(dir)
}

// replacementOf is the record that replaced the chat id. The address is checked
// before a path is made from it. A folder that is not trusted, and a record of
// that chat that cannot be read, are errors.
func replacementOf(s Store, id string) (replacement, bool, error) {
	if err := model.ValidateSessionAddress(id); err != nil {
		return replacement{}, false, err
	}
	if missing, err := stateFolderState(s, replacementsDir); missing || err != nil {
		return replacement{}, false, err
	}
	record, err := readReplacement(s, replacementFile(s, id))
	if errors.Is(err, os.ErrNotExist) {
		return replacement{}, false, nil
	}
	if err != nil {
		return replacement{}, false, err
	}
	return record, true, nil
}

// replacedRecord is replacementOf for routing and discovery, which only follow
// records: a folder that is not trusted, or a record that cannot be read, gives no
// successor. A check that lets a chat act uses replaceFence instead.
func replacedRecord(s Store, id string) (replacement, bool) {
	record, ok, err := replacementOf(s, id)
	return record, ok && err == nil
}

// readReplacements reads every record. A file that is not valid is skipped and
// counted. A folder that is not trusted is an error; a folder that is not there
// has no records.
func readReplacements(s Store) ([]replacement, int, error) {
	if missing, err := stateFolderState(s, replacementsDir); missing || err != nil {
		return nil, 0, err
	}
	entries, err := os.ReadDir(filepath.Join(s.dir, replacementsDir))
	if err != nil {
		return nil, 0, err
	}
	var records []replacement
	skipped := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		record, err := readReplacement(s, filepath.Join(s.dir, replacementsDir, entry.Name()))
		if err != nil {
			skipped++
			continue
		}
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Old.ID < records[j].Old.ID })
	return records, skipped, nil
}

// replacedIDs is the set of chats that were replaced, for the discovery view.
func replacedIDs(s Store) map[string]bool {
	records, _, _ := readReplacements(s)
	ids := make(map[string]bool, len(records))
	for _, record := range records {
		ids[record.Old.ID] = true
	}
	return ids
}

// isAddress says that id is a complete session address.
func isAddress(id string) bool { return model.ValidateSessionAddress(id) == nil }

// replaceFence refuses a chat that was replaced. It refuses as well when it cannot
// be told whether the chat was replaced: a folder that is not trusted, or a record
// of that chat that cannot be read. A bad address has no record; its caller refuses it.
func replaceFence(s Store, id string) error {
	if !isAddress(id) {
		return nil
	}
	record, replaced, err := replacementOf(s, id)
	switch {
	case err != nil:
		return replacedError{model.NewError(model.CodeUnavailable, "the replacement records cannot be read, so nothing is done for %s: %v", id, err)}
	case replaced:
		return replacedRefusal(s, record)
	}
	return nil
}

// successorOf follows the replacements from id to the chat that has not been
// replaced. A chat that was not replaced is its own successor.
func successorOf(s Store, id string) string {
	for range maxReplacementChain {
		record, ok := replacedRecord(s, id)
		if !ok {
			return id
		}
		id = record.New.ID
	}
	return id
}

// routableName says that a name can reach a chat: it is a name the resolver treats
// as a name, not as an address.
func routableName(s Store, name string) bool {
	return name != "" && usableOwnerName(s, name) == nil
}

// routedName is a name that reaches a chat without being its native name.
type routedName struct{ name, id string }

// routedNames are the names that the owner gave (zalki name) and the names of
// replacements, each with the chat that it reaches now: the chat is followed
// through its replacements. A folder that is not trusted has no names.
func routedNames(s Store) []routedName {
	routed, _ := routedNamesRead(s)
	return routed
}

// routedNamesRead is routedNames. It also says how many records could not be read
// (a folder that cannot be read counts once), because a name in them would reach a chat.
func routedNamesRead(s Store) ([]routedName, int) {
	var routed []routedName
	unread := 0
	owned, skipped, err := readOwnerNames(s)
	unread += skipped + unreadRecordFolder(err)
	for _, record := range owned {
		routed = append(routed, routedName{record.Name, successorOf(s, record.ID)})
	}
	replaced, skipped, err := readReplacements(s)
	unread += skipped + unreadRecordFolder(err)
	for _, record := range replaced {
		if routableName(s, record.Name) {
			routed = append(routed, routedName{record.Name, successorOf(s, record.New.ID)})
		}
	}
	return routed, unread
}

// unreadRecordFolder is 1 when a folder of records could not be read at all.
func unreadRecordFolder(err error) int {
	if err != nil {
		return 1
	}
	return 0
}

// nameHolders are the live chats that the name reaches, each once: the chats with
// that native name and the chats that a routed name reaches. kind narrows it to
// one client when it is not empty.
func nameHolders(s Store, sessions []model.Session, name, kind string) []model.Session {
	var holders []model.Session
	add := func(v model.Session) {
		if (kind == "" || v.Kind == kind) && !hasSession(holders, v.ID) {
			holders = append(holders, v)
		}
	}
	for _, v := range sessions {
		if v.Name == name {
			add(v)
		}
	}
	for _, routed := range routedNames(s) {
		if routed.name != name {
			continue
		}
		for _, v := range sessions {
			if v.ID == routed.id {
				add(v)
			}
		}
	}
	return holders
}

func hasSession(sessions []model.Session, id string) bool {
	for _, v := range sessions {
		if v.ID == id {
			return true
		}
	}
	return false
}

// replacedRefusal is the refusal that says the chat was replaced, and where to
// send instead when the new chat is there to be seen.
func replacedRefusal(s Store, record replacement) error {
	text := "This chat was replaced"
	if len(record.At) >= len("2006-01-02") {
		text += " on " + record.At[:len("2006-01-02")]
	}
	text += "."
	if sessions, err := s.sessions(); err == nil {
		visible, _ := s.SessionLimits().HideIdleSessions(sessions, time.Now())
		if next := successorOf(s, record.New.ID); hasSession(visible, next) {
			if holders := nameHolders(s, sessions, record.Name, ""); routableName(s, record.Name) && len(holders) == 1 && holders[0].ID == next {
				text += " Send to " + strconv.Quote(record.Name) + " or to " + next + "."
			} else {
				text += " Send to " + next + "."
			}
			return replacedError{model.NewError(model.CodeUnavailable, "%s", text)}
		}
	}
	return replacedError{model.NewError(model.CodeUnavailable, "%s Ask the owner for its new address.", text)}
}

// PlanReplace builds the plan to replace the chat old with the chat next. name is
// the name that should reach the new chat; with no name, the name of the old chat
// is used if it has one. It changes nothing.
func (s Store) PlanReplace(old, next, name string) (ReplacePlan, error) {
	var plan ReplacePlan
	err := s.readLocked(func() error {
		var err error
		plan, err = planReplace(s, old, next, name)
		return err
	})
	return plan, err
}

// CommitReplace does the plan if it is still the same plan now. It also takes the
// journal lock. The record of the replacement is written first: it is the point
// where the old address stops working. Retiring the old chat and settling its
// messages follow, and a plan that is already done does them again if they were
// not finished. proof is the way the owner confirmed.
func (s Store) CommitReplace(plan ReplacePlan, proof string) error {
	return s.locked(func() error {
		fresh, err := planReplace(s, plan.Old.ID, plan.New.ID, plan.asked)
		if err != nil {
			return err
		}
		if fresh.facts != plan.facts {
			return model.NewError(model.CodeConflict, "Something changed. Nothing was done.")
		}
		if !fresh.Done {
			if err := writeReplacement(s, fresh, proof); err != nil {
				return err
			}
		}
		record, ok, err := replacementOf(s, plan.Old.ID)
		if err != nil || !ok {
			return errors.Join(err, model.NewError(model.CodeConflict, "the replacement was not recorded"))
		}
		return finishReplacement(s, record)
	})
}

func writeReplacement(s Store, plan ReplacePlan, proof string) error {
	old, err := s.session(plan.Old.ID)
	if err != nil {
		return err
	}
	next, err := s.session(plan.New.ID)
	if err != nil {
		return err
	}
	record := replacement{
		Schema: recordSchema,
		Old:    replacedChat{ID: old.ID, Generation: old.Generation, Kind: old.Kind, CWD: old.CWD, Name: plan.Old.Name},
		New:    replacedChat{ID: next.ID, Generation: next.Generation, Kind: next.Kind, CWD: next.CWD, Name: plan.New.Name},
		Name:   plan.Name, At: model.Timestamp(), Proof: proof,
	}
	encoded, err := statefile.EncodeJSON(record, maxReplacementFileBytes)
	if err != nil {
		return err
	}
	path := replacementFile(s, old.ID)
	if err := privateDir(filepath.Dir(path)); err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, encoded)
}

// finishReplacement does what follows the record of a replacement: the messages
// the old chat held for a permission prompt are not sent, the old chat is
// retired, and every message that waits for it with no outcome becomes unknown.
// It can run again after a crash, and changes nothing that is already done.
func finishReplacement(s Store, record replacement) error {
	if err := retireReplaced(s, record.Old.ID); err != nil {
		return err
	}
	_, err := s.eachReadableMessage(func(msg model.Message) error {
		if msg.To != record.Old.ID || !waitsForOutcome(msg) {
			return nil
		}
		return settleReplacedMessage(s, &msg)
	})
	return err
}

// waitsForOutcome says that the message has no outcome yet: an open attempt or a
// pending hook delivery.
func waitsForOutcome(msg model.Message) bool {
	return msg.WaitsForHook() || msg.IsOpenAttempt()
}

// settleReplacedMessage ends a message of a replaced chat as unknown, and saves it.
func settleReplacedMessage(s Store, msg *model.Message) error {
	if err := msg.SettleReplacedByOwner(); err != nil {
		return err
	}
	return s.saveMessage(fitRecord(*msg))
}

// finishForReplacedChat settles a message that gets a receipt after its chat was
// replaced, and reports whether it did. Whatever the receipt says, the chat may have
// read the message, so the outcome is unknown. A receipt that proves nothing was
// sent, and a message that already has an outcome, stay as they are.
func finishForReplacedChat(s Store, msg *model.Message, receipt model.Receipt) (bool, error) {
	if receipt.Status == model.StatusNotSent || !waitsForOutcome(*msg) || !isAddress(msg.To) {
		return false, nil
	}
	_, replaced, err := replacementOf(s, msg.To)
	if err != nil {
		return false, err
	}
	if !replaced {
		return false, nil
	}
	return true, settleReplacedMessage(s, msg)
}

// retireReplaced settles what the old chat held for a permission prompt and retires it.
func retireReplaced(s Store, id string) error {
	v, err := s.session(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	held, err := approvals(s).settleApprovalQueue(v.ID, "this chat was replaced", v.ApprovalHeld)
	if err != nil {
		return err
	}
	if v.Retired && held == v.ApprovalHeld {
		return nil
	}
	if !v.Retired {
		retireSession(&v, replacedReason)
	}
	v.ApprovalHeld = held
	if err := saveSessionFor(s, v, model.CauseSessionEnd); err != nil {
		return err
	}
	s.logEvent(slog.LevelInfo, "session.replaced", eventData{Actor: v.ID, Agent: v.Kind, Generation: v.Generation, State: v.State})
	return nil
}

// repairReplacements finishes the replacements that a crash left half done.
func repairReplacements(s Store) error {
	records, _, err := readReplacements(s)
	if err != nil {
		return err
	}
	for _, record := range records {
		if err := finishReplacement(s, record); err != nil {
			return err
		}
	}
	return nil
}

// settledByReplacement says that the message ended because its chat was replaced.
func settledByReplacement(msg model.Message) bool {
	return msg.Status == model.StatusUnknownTimeout && msg.Receipt != nil && msg.Receipt.Error == model.ReplacedChatNote
}

// replaceChat is a chat as discovery shows it, for a plan.
func replaceChat(v model.Session) ReplaceChat {
	line := ReplaceChat{ID: v.ID, Kind: v.Kind, CWD: v.CWD, Name: v.Name, State: string(v.State)}
	if v.Retired {
		line.State = string(model.StateRetired)
	}
	return line
}

// liveChat is the registered chat that can take the name now, as discovery shows it.
func liveChat(s Store, id string, live []model.Session) (model.Session, error) {
	if err := model.ValidateSessionAddress(id); err != nil {
		return model.Session{}, err
	}
	v, err := s.session(id)
	if errors.Is(err, os.ErrNotExist) {
		return model.Session{}, model.NewError(model.CodeNotFound, "no registered session %q", id)
	}
	if err != nil {
		return model.Session{}, err
	}
	if v.Retired {
		return model.Session{}, model.NewError(model.CodeUnavailable, "%s has retired and cannot take over", id)
	}
	for _, candidate := range live {
		if candidate.ID == id {
			return candidate, nil
		}
	}
	return model.Session{}, model.NewError(model.CodeUnavailable, "%s is not running and cannot take over", id)
}

func planReplace(s Store, oldID, nextID, asked string) (ReplacePlan, error) {
	if err := checkReplaceRequest(s, oldID, nextID, asked); err != nil {
		return ReplacePlan{}, err
	}
	record, replaced, err := replacementOf(s, oldID)
	if err != nil {
		return ReplacePlan{}, err
	}
	if replaced {
		return donePlan(record, nextID, asked)
	}
	old, next, live, err := loadReplaceChats(s, oldID, nextID)
	if err != nil {
		return ReplacePlan{}, err
	}
	return buildReplacePlan(s, old, next, live, asked)
}

func checkReplaceRequest(s Store, oldID, nextID, asked string) error {
	if err := model.ValidateSessionAddress(oldID); err != nil {
		return err
	}
	if oldID == nextID {
		return model.NewError(model.CodeInvalidInput, "a chat cannot replace itself")
	}
	if asked == "" {
		return nil
	}
	return usableOwnerName(s, asked)
}

// loadReplaceChats reads the old chat, as discovery would show it, the new chat,
// which must be live and not replaced, and all live chats.
func loadReplaceChats(s Store, oldID, nextID string) (old, next model.Session, live []model.Session, err error) {
	if _, taken, err := replacementOf(s, nextID); err != nil || taken {
		if err == nil {
			err = model.NewError(model.CodeConflict, "%s was replaced and cannot take over", nextID)
		}
		return old, next, nil, err
	}
	old, err = s.session(oldID)
	if errors.Is(err, os.ErrNotExist) {
		return old, next, nil, model.NewError(model.CodeNotFound, "no registered session %q", oldID)
	}
	if err != nil {
		return old, next, nil, err
	}
	shown := []model.Session{old}
	s.nativeNames(shown)
	if live, err = s.sessions(); err != nil {
		return old, next, nil, err
	}
	next, err = liveChat(s, nextID, live)
	return shown[0], next, live, err
}

// buildReplacePlan names what the owner is shown, and the facts it was built from. A
// name that the old chat has by itself goes to the new chat; a name that the owner
// gave it follows the replacement without a record of its own.
func buildReplacePlan(s Store, old, next model.Session, live []model.Session, asked string) (ReplacePlan, error) {
	name := asked
	if name == "" && old.NameSource != ownerNameSource && routableName(s, old.Name) {
		name = old.Name
	}
	plan := ReplacePlan{Name: name, Old: replaceChat(old), New: replaceChat(next), asked: asked}
	facts := []string{"replace", old.ID, old.Generation, old.Kind, old.CWD, old.Name, strconv.FormatBool(old.Retired), next.ID, next.Generation, next.Kind, next.CWD, next.Name, name}
	if name != "" {
		var others []model.Session
		for _, v := range nameHolders(s, live, name, "") {
			if v.ID != old.ID && v.ID != next.ID {
				others = append(others, v)
			}
		}
		if len(others) > 0 {
			return ReplacePlan{}, model.NewError(model.CodeConflict, "the name %q is already used by: %s", name, listText(others, len(others), time.Now(), nil))
		}
	}
	plan.facts = planFacts(facts...)
	return plan, nil
}

// donePlan is the plan of a replacement that is recorded: the same chats give
// "already done", and anything else is refused.
func donePlan(record replacement, nextID, asked string) (ReplacePlan, error) {
	if record.New.ID != nextID {
		return ReplacePlan{}, model.NewError(model.CodeConflict, "%s was already replaced by %s", record.Old.ID, record.New.ID)
	}
	if asked != "" && asked != record.Name {
		return ReplacePlan{}, model.NewError(model.CodeConflict, "%s was already replaced by %s with the name %q", record.Old.ID, nextID, record.Name)
	}
	exact, _ := json.Marshal(record)
	return ReplacePlan{
		Done: true, Name: record.Name, asked: asked,
		Old:   ReplaceChat{ID: record.Old.ID, Kind: record.Old.Kind, CWD: record.Old.CWD, Name: record.Old.Name, State: string(model.StateRetired)},
		New:   ReplaceChat{ID: record.New.ID, Kind: record.New.Kind, CWD: record.New.CWD, Name: record.New.Name},
		facts: planFacts("replace", "done", string(exact)),
	}, nil
}
