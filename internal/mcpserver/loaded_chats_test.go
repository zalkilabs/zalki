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
