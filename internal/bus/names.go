package bus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

const (
	namesDir = "names"
	// maxOwnerNameFileBytes bounds one owner name record.
	maxOwnerNameFileBytes = 4 * 1024
	// ownerNameSource marks a name that the owner gave, in the discovery view.
	ownerNameSource = "owner"
)

// OwnerName is a name that the owner gave to a chat with zalki name. It is kept
// in its own file, so no session record changes. Zalki never deletes it by itself.
type OwnerName struct {
	Schema     int    `json:"schema"`
	Name       string `json:"name"`
	ID         string `json:"id"`
	Generation string `json:"generation"`
	At         string `json:"at"`
	// Proof is the way the owner confirmed: a label, never a secret.
	Proof string `json:"proof"`
}

// NamePlan is what zalki name would do now. The owner is shown it, and CommitName
// does it only if nothing it was built from has changed.
type NamePlan struct {
	// Remove is true when the plan takes the name away.
	Remove bool
	// Done is true when the state is already as the plan wants it.
	Done bool
	Name string
	// The chat that has the name after the change (or before it, for a removal),
	// as the owner is shown it. Gone is true when its record is missing.
	ID, Kind, CWD, ChatName, State string
	Gone                           bool
	facts                          string
}

func ownerNameFile(s Store, name string) string {
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(s.dir, namesDir, hex.EncodeToString(sum[:16])+".json")
}

// readOwnerName reads one record. A record that is not strict, has a wrong
// schema, a bad name or address, or lies in the file of another name is refused.
func readOwnerName(s Store, path string) (OwnerName, error) {
	var record OwnerName
	raw, err := statefile.ReadBytes(path, maxOwnerNameFileBytes)
	if err != nil {
		return record, err
	}
	if err := statefile.DecodeStrictRecordJSON(raw, &record); err != nil {
		return OwnerName{}, err
	}
	if record.Schema != recordSchema {
		return OwnerName{}, model.NewError(model.CodeUnsupportedSchema, "unsupported owner name schema %d", record.Schema)
	}
	if !model.ValidName(record.Name) || model.ValidateSessionAddress(record.ID) != nil || ownerNameFile(s, record.Name) != path {
		return OwnerName{}, model.NewError(model.CodeInvalidIdentity, "owner name record does not match its file")
	}
	return record, nil
}

// ownerNamesDir checks the names folder before anything is read from it or
// removed in it. A folder that is not there is fine; a link, or a folder that
// is not private, is an error.
func ownerNamesDir(s Store) (missing bool, err error) {
	dir := filepath.Join(s.dir, namesDir)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	return false, fsutil.CheckPrivateDir(dir)
}

// OwnerNames lists the owner names by name, and how many files were skipped
// because they were not valid records.
func (s Store) OwnerNames() ([]OwnerName, int, error) {
	var names []OwnerName
	var skipped int
	err := s.readLocked(func() (err error) {
		names, skipped, err = readOwnerNames(s)
		return err
	})
	return names, skipped, err
}

// readOwnerNames reads every record. A file that is not valid is skipped and
// counted. A folder that is not trusted is an error; a folder that is not
// there has no names.
func readOwnerNames(s Store) ([]OwnerName, int, error) {
	if missing, err := ownerNamesDir(s); missing || err != nil {
		return nil, 0, err
	}
	entries, err := os.ReadDir(filepath.Join(s.dir, namesDir))
	if err != nil {
		return nil, 0, err
	}
	var names []OwnerName
	skipped := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		record, err := readOwnerName(s, filepath.Join(s.dir, namesDir, entry.Name()))
		if err != nil {
			skipped++
			continue
		}
		names = append(names, record)
	}
	sort.Slice(names, func(i, j int) bool { return names[i].Name < names[j].Name })
	return names, skipped, nil
}

// withOwnerNames gives a chat its owner name in the discovery view when its
// client gave it no name. A chat with a name of its own keeps it; the owner name
// still routes (see resolve).
func withOwnerNames(s Store, sessions []model.Session) {
	names, _, _ := readOwnerNames(s)
	for _, record := range names {
		for i := range sessions {
			if sessions[i].ID == record.ID && sessions[i].Name == "" {
				sessions[i].Name, sessions[i].NameSource = record.Name, ownerNameSource
			}
		}
	}
}

// withOwnerHolder adds the chat that the owner gave the name to the chats that have the
// name already, once, when its kind fits.
func withOwnerHolder(s Store, sessions, matches []model.Session, name, kind string) []model.Session {
	owner, ok := ownerNamed(s, sessions, name)
	if !ok || (kind != "" && owner.Kind != kind) || slices.ContainsFunc(matches, func(v model.Session) bool { return v.ID == owner.ID }) {
		return matches
	}
	return append(matches, owner)
}

// ownerNamed is the live session that the owner gave the name, if there is one.
func ownerNamed(s Store, sessions []model.Session, name string) (model.Session, bool) {
	if missing, err := ownerNamesDir(s); missing || err != nil {
		return model.Session{}, false
	}
	record, err := readOwnerName(s, ownerNameFile(s, name))
	if err != nil {
		return model.Session{}, false
	}
	for _, v := range sessions {
		if v.ID == record.ID {
			return v, true
		}
	}
	return model.Session{}, false
}

// PlanName builds the plan to give the chat id the name. It changes nothing.
func (s Store) PlanName(id, name string) (NamePlan, error) {
	var plan NamePlan
	err := s.readLocked(func() error {
		var err error
		plan, err = planName(s, id, name)
		return err
	})
	return plan, err
}

// PlanNameRemoval builds the plan to take the owner name away. It changes nothing.
func (s Store) PlanNameRemoval(name string) (NamePlan, error) {
	var plan NamePlan
	err := s.readLocked(func() error {
		var err error
		plan, err = planRemoval(s, name)
		return err
	})
	return plan, err
}

// CommitName does the plan if it is still the same plan now. It also takes the
// journal lock, so two commands do not write at once. A plan that is already
// done is not written again. proof is the way the owner confirmed.
func (s Store) CommitName(plan NamePlan, proof string) error {
	return s.locked(func() error {
		var fresh NamePlan
		var err error
		if plan.Remove {
			fresh, err = planRemoval(s, plan.Name)
		} else {
			fresh, err = planName(s, plan.ID, plan.Name)
		}
		if err != nil {
			return err
		}
		if fresh.facts != plan.facts {
			return model.NewError(model.CodeConflict, "Something changed. Nothing was done.")
		}
		if fresh.Done {
			return nil
		}
		if plan.Remove {
			return removeOwnerName(s, plan.Name)
		}
		return writeOwnerName(s, plan, proof)
	})
}

func removeOwnerName(s Store, name string) error {
	path := ownerNameFile(s, name)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return fsutil.SyncDir(filepath.Dir(path))
}

func writeOwnerName(s Store, plan NamePlan, proof string) error {
	session, err := s.session(plan.ID)
	if err != nil {
		return err
	}
	record := OwnerName{Schema: recordSchema, Name: plan.Name, ID: plan.ID, Generation: session.Generation, At: model.Timestamp(), Proof: proof}
	encoded, err := statefile.EncodeJSON(record, maxOwnerNameFileBytes)
	if err != nil {
		return err
	}
	path := ownerNameFile(s, plan.Name)
	if err := privateDir(filepath.Dir(path)); err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, encoded)
}

// usableOwnerName refuses a name that could be taken for an address: a bare
// UUID, anything written like a complete address (whatever its kind, plugin
// addresses too), or the start of an address with a client kind.
func usableOwnerName(s Store, name string) error {
	if !model.ValidName(name) {
		return model.NewError(model.CodeInvalidInput, "a name must be one line of text without spaces at its ends")
	}
	if prefix, _, ok := strings.Cut(name, ":"); ok {
		if _, err := s.registry.Lookup(prefix); err == nil {
			return model.NewError(model.CodeInvalidInput, "a name cannot start with a client name and a colon")
		}
	}
	if _, err := model.UUID(name); err == nil || model.ValidateSessionAddress(name) == nil {
		return model.NewError(model.CodeInvalidInput, "a name cannot look like an ID")
	}
	return nil
}

// chatLine fills the part of a plan that describes a chat.
func chatLine(plan *NamePlan, v model.Session) {
	plan.ID, plan.Kind, plan.CWD, plan.ChatName, plan.State = v.ID, v.Kind, v.CWD, v.Name, string(v.State)
	if v.Retired {
		plan.State = string(model.StateRetired)
	}
}

func planName(s Store, id, name string) (NamePlan, error) {
	if err := usableOwnerName(s, name); err != nil {
		return NamePlan{}, err
	}
	target, live, err := nameTarget(s, id)
	if err != nil {
		return NamePlan{}, err
	}
	plan := NamePlan{Name: name}
	chatLine(&plan, target)
	facts := []string{id, target.Generation, target.Kind, target.CWD, target.Name, name}
	done, err := checkOwnerRecords(s, id, name)
	if err != nil {
		return NamePlan{}, err
	}
	if done {
		plan.Done, plan.facts = true, planFacts(append(facts, "done")...)
		return plan, nil
	}
	var others []model.Session
	for _, v := range live {
		if v.Name == name && v.ID != id {
			others = append(others, v)
			facts = append(facts, v.ID)
		}
	}
	if len(others) > 0 {
		return NamePlan{}, model.NewError(model.CodeConflict, "the name %q is already used by: %s", name, listText(others, len(others), time.Now(), nil))
	}
	if target.Name == name {
		return NamePlan{}, model.NewError(model.CodeConflict, "%q is already the name of this chat", name)
	}
	plan.facts = planFacts(facts...)
	return plan, nil
}

// planFacts joins what a plan was built from, so CommitName can see any change.
func planFacts(parts ...string) string {
	encoded, _ := json.Marshal(parts)
	return string(encoded)
}

// nameTarget is the registered, live chat that gets the name, as discovery shows it,
// and all live chats.
func nameTarget(s Store, id string) (model.Session, []model.Session, error) {
	if err := model.ValidateSessionAddress(id); err != nil {
		return model.Session{}, nil, err
	}
	target, err := s.session(id)
	if errors.Is(err, os.ErrNotExist) {
		return model.Session{}, nil, model.NewError(model.CodeNotFound, "no registered session %q", id)
	}
	if err != nil {
		return model.Session{}, nil, err
	}
	if target.Retired {
		return model.Session{}, nil, model.NewError(model.CodeUnavailable, "%s has retired and cannot be named", id)
	}
	live, err := s.sessions()
	if err != nil {
		return model.Session{}, nil, err
	}
	for _, v := range live {
		if v.ID == id {
			target = v
		}
	}
	return target, live, nil
}

// checkOwnerRecords refuses a second name for the chat, and a name that another
// chat has, live or not: only --remove frees a name. It reports true when the chat
// already has this name.
func checkOwnerRecords(s Store, id, name string) (bool, error) {
	owned, _, err := readOwnerNames(s)
	if err != nil {
		return false, err
	}
	// A file for this exact name that cannot be read stays as it is: it may be
	// a record that this version does not understand.
	if _, err := readOwnerName(s, ownerNameFile(s, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, model.NewError(model.CodeConflict, "the name %q has a record that cannot be read; it is left as it is", name)
	}
	for _, record := range owned {
		switch {
		case record.Name == name && record.ID == id:
			return true, nil
		case record.ID == id:
			return false, model.NewError(model.CodeConflict, "this chat already has the name %q; run zalki name --remove %q first", record.Name, record.Name)
		case record.Name == name:
			return false, model.NewError(model.CodeConflict, "the name %q already belongs to %s; run zalki name --remove %q first", name, record.ID, name)
		}
	}
	return false, nil
}

func planRemoval(s Store, name string) (NamePlan, error) {
	missing, err := ownerNamesDir(s)
	if err != nil {
		return NamePlan{}, err
	}
	if missing {
		return NamePlan{}, model.NewError(model.CodeNotFound, "there is no owner name %q", name)
	}
	record, err := readOwnerName(s, ownerNameFile(s, name))
	if errors.Is(err, os.ErrNotExist) {
		return NamePlan{}, model.NewError(model.CodeNotFound, "there is no owner name %q", name)
	}
	if err != nil {
		return NamePlan{}, err
	}
	plan := NamePlan{Remove: true, Name: name, ID: record.ID, Gone: true}
	var generation string
	var retired bool
	if v, err := s.session(record.ID); err == nil {
		plan.Gone = false
		chatLine(&plan, v)
		generation, retired = v.Generation, v.Retired
	}
	exact, _ := json.Marshal(record)
	plan.facts = planFacts("remove", name, string(exact), plan.Kind, plan.CWD, plan.ChatName, strconv.FormatBool(plan.Gone), generation, strconv.FormatBool(retired))
	return plan, nil
}
