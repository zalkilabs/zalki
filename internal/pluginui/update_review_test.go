package pluginui

import (
	"slices"
	"testing"
)

func TestRenderUpdateShowsAccessAndBuildChanges(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*UpdatePlan)
		want   string
	}{
		{
			name:   "STATUS grant",
			change: func(p *UpdatePlan) { p.Status = false },
			want:   "STATUS: true -> false (scope all sessions, now and later)",
		},
		{
			name:   "READ grant",
			change: func(p *UpdatePlan) { p.Previous.Read = nil },
			want:   "READ: nobody -> \"reader\"",
		},
		{
			name:   "removed READ target",
			change: func(p *UpdatePlan) { p.Previous.Read = []string{reviewActorA, reviewActorB} },
			want:   "READ: " + reviewActorA + ", " + reviewActorB + " -> \"reader\" (removed targets)",
		},
		{
			name: "changed build",
			change: func(p *UpdatePlan) {
				p.Install.Build = []string{"go", "build", "-trimpath"}
			},
			want: `Built here with: ["go", "build", "-trimpath"]  Runs: ["bin/plugin"] Was: ["go", "build"]`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan := UpdatePlan{
				Install: InstallPlan{
					Name: "demo", ID: "local/demo", Version: "0.2.0", Source: "/plugin",
					Build: []string{"go", "build"}, Run: []string{"bin/plugin"},
					Requested: RequestedAccess{Status: true, Send: true, Read: true},
					Send:      []string{reviewActorC}, Read: []string{reviewActorB},
					Candidates: []Target{{ID: reviewActorB, Name: "reader"}, {ID: reviewActorC, Name: "receiver"}},
				},
				Enabled: "enabled", Scope: "all sessions, now and later",
				Status: true, TreeSHA256: "abcdef012345",
				Previous: PreviousInstall{
					Requested: RequestedAccess{Status: true, Send: true, Read: true},
					Status:    true, Send: []string{reviewActorC}, Read: []string{reviewActorB},
					Build: []string{"go", "build"}, Source: "/plugin",
					TreeSHA256: "123456789abc", PinSHA256: "012345abcdef",
				},
			}
			test.change(&plan)
			lines, err := RenderUpdate(plan)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(lines, test.want) {
				t.Fatalf("update review missing line %q in %q", test.want, lines)
			}
		})
	}
}
