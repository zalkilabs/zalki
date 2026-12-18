package mcpserver

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
)

// loadedRowsBus is a bus that shows the chats named in notLoaded as unable to wake.
type loadedRowsBus struct {
	rowsBus
	notLoaded map[string]bool
	// asked collects the IDs of the rows that were given to the view.
	asked *[]string
}

func (b loadedRowsBus) ShowLoadedChats(_ context.Context, rows []bus.AgentInfo) []bus.AgentInfo {
	shown := make([]bus.AgentInfo, len(rows))
	for _, row := range rows {
		if b.asked != nil {
			*b.asked = append(*b.asked, row.ID)
		}
	}
	for i, row := range rows {
		if b.notLoaded[row.ID] {
			cannot := false
			row.IdleWake = &cannot
		}
		shown[i] = row
	}
	return shown
}

// list_agents asks the bus for the loaded chats, and shows what it answers.
func TestListAgentsShowsAChatThatIsNotLoadedAsUnableToWake(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	rows := []bus.AgentInfo{{ID: "codex:a", UpdatedAt: now}, {ID: "codex:b", UpdatedAt: now}}
	service := loadedRowsBus{rowsBus: rowsBus{fakeBus: &fakeBus{}, rows: rows}, notLoaded: map[string]bool{"codex:a": true}}
	output := listAgents(t, service, map[string]any{})
	if len(output.Data) != 2 || output.Data[0].ID != "codex:a" || output.Data[0].IdleWake == nil || *output.Data[0].IdleWake || output.Data[1].IdleWake != nil {
		t.Fatalf("rows = %+v", output.Data)
	}
}

// Rows that the list hides are not asked about. With include_idle they are shown,
// so they are asked.
func TestHiddenRowsAreNotAskedAboutLoadedChats(t *testing.T) {
	fresh := time.Now().UTC().Format(time.RFC3339)
	old := time.Now().Add(-100 * time.Hour).UTC().Format(time.RFC3339)
	rows := []bus.AgentInfo{{ID: "codex:old", UpdatedAt: old}, {ID: "codex:fresh", UpdatedAt: fresh}}
	for _, test := range []struct {
		args map[string]any
		want []string
	}{
		{map[string]any{}, []string{"codex:fresh"}},
		{map[string]any{"include_idle": true}, []string{"codex:old", "codex:fresh"}},
	} {
		var asked []string
		listAgents(t, loadedRowsBus{rowsBus: rowsBus{fakeBus: &fakeBus{}, rows: rows}, asked: &asked}, test.args)
		if strings.Join(asked, ",") != strings.Join(test.want, ",") {
			t.Fatalf("%v: asked %v, want %v", test.args, asked, test.want)
		}
	}
}

// factsBus is a bus that can show both facts. It records the rows that each view was
// given and the context that each view was given.
type factsBus struct {
	rowsBus
	archived      map[string]bool
	loadedAsked   *[]string
	archivedAsked *[]string
	loadedCtx     *context.Context // what the loaded view was given
	archivedCtx   *context.Context // what the archived view was given
}

func (b factsBus) ShowLoadedChats(ctx context.Context, rows []bus.AgentInfo) []bus.AgentInfo {
	if b.loadedAsked != nil {
		for _, row := range rows {
			*b.loadedAsked = append(*b.loadedAsked, row.ID)
		}
	}
	if b.loadedCtx != nil {
		*b.loadedCtx = ctx
	}
	return rows
}

func (b factsBus) ShowArchivedChats(ctx context.Context, rows []bus.AgentInfo) []bus.AgentInfo {
	if b.archivedCtx != nil {
		*b.archivedCtx = ctx
	}
	shown := make([]bus.AgentInfo, len(rows))
	for i, row := range rows {
		if b.archivedAsked != nil {
			*b.archivedAsked = append(*b.archivedAsked, row.ID)
		}
		if b.archived[row.ID] {
			row.State = "archived"
		}
		shown[i] = row
	}
	return shown
}

// list_agents shows the archived state that the bus answers, after the loaded view.
func TestListAgentsShowsAnArchivedChat(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	rows := []bus.AgentInfo{{ID: "codex:a", UpdatedAt: now}, {ID: "codex:b", UpdatedAt: now}}
	service := factsBus{rowsBus: rowsBus{fakeBus: &fakeBus{}, rows: rows}, archived: map[string]bool{"codex:a": true}}
	output := listAgents(t, service, map[string]any{})
	if len(output.Data) != 2 || output.Data[0].State != "archived" || output.Data[1].State != "" {
		t.Fatalf("rows = %+v", output.Data)
	}
}

// Hidden rows are asked about neither fact.
func TestHiddenRowsAreNotAskedAboutArchivedChats(t *testing.T) {
	fresh := time.Now().UTC().Format(time.RFC3339)
	old := time.Now().Add(-100 * time.Hour).UTC().Format(time.RFC3339)
	rows := []bus.AgentInfo{{ID: "codex:old", UpdatedAt: old}, {ID: "codex:fresh", UpdatedAt: fresh}}
	var asked []string
	output := listAgents(t, factsBus{rowsBus: rowsBus{fakeBus: &fakeBus{}, rows: rows}, archivedAsked: &asked}, map[string]any{})
	if strings.Join(asked, ",") != "codex:fresh" || len(output.Data) != 1 {
		t.Fatalf("asked %v, rows %+v", asked, output.Data)
	}
}

// The two views share one time limit: both are given the one context that carries
// it, which is not the context of the caller. What the limit does is tested in
// the bus package, with the real questions.
func TestTheTwoViewsAreGivenOneSharedLimit(t *testing.T) {
	var loaded, archived context.Context
	service := factsBus{rowsBus: rowsBus{fakeBus: &fakeBus{}}, loadedCtx: &loaded, archivedCtx: &archived}
	caller := t.Context()
	withChatFacts(caller, service, []bus.AgentInfo{{ID: "codex:a"}})
	if loaded == nil || archived == nil {
		t.Fatal("a view was not asked")
	}
	if loaded != archived {
		t.Fatal("the two views were given different limits")
	}
	if loaded == caller {
		t.Fatal("the views were given the context of the caller, without a limit")
	}
}
