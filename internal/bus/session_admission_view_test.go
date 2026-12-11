package bus

import (
	"testing"
)

func TestAdmissionRosterFormattingIsReadOnlyAndShowsHeldTarget(t *testing.T) {
	b := newAdmissionBed(t)
	b.addChat(t, &b.owner)
	before := admissionBoundaryBytes(t, b.store)
	files := admissionFilesFor(b.store)
	records, err := files.records()
	if err != nil {
		t.Fatal(err)
	}
	writes := 0
	files.observe = func(kind string) {
		if kind == "write" || kind == "pending-write" {
			writes++
		}
	}
	b.service.Store.admissionIO = &files
	for range 3 {
		rows, _, err := b.service.DiscoverWithWarnings(b.chat.ID, b.key)
		if err != nil {
			t.Fatal(err)
		}
		assertAdmissionRosterState(t, rows, b.chat.ID, true)
	}
	if writes != 0 {
		t.Fatalf("formatting performed %d admission mutations", writes)
	}
	requireAdmissionBytesUnchanged(t, before, admissionBoundaryBytes(t, b.store))
	after, err := files.records()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != len(after) {
		t.Fatal("formatting created admission evidence")
	}
	if _, err := b.send(t, newID(), "still refused"); !isAdmissionPreAcceptance(err) {
		t.Fatal("formatting restored target", err)
	}
	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal(err)
	}
	rows, _, err := b.service.DiscoverWithWarnings("", "")
	if err != nil {
		t.Fatal(err)
	}
	assertAdmissionRosterState(t, rows, b.chat.ID, false)
}

func assertAdmissionRosterState(t *testing.T, rows []AgentInfo, actor string, unavailable bool) {
	t.Helper()
	for _, row := range rows {
		if row.ID == actor {
			if row.Unavailable != unavailable {
				t.Fatal("wrong roster admission view", row.Unavailable, unavailable)
			}
			return
		}
	}
	t.Fatal("chat disappeared from roster")
}
