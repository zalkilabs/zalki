package pluginui

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestPluginReviewScreens(t *testing.T) {
	raw, err := os.ReadFile("testdata/plugin-review-screens.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string][]string
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatal(err)
	}
	for name, want := range expected {
		t.Run(name, func(t *testing.T) {
			p := InstallPlan{Name: name, ID: "zalkilabs/" + name, Version: "0.1.0", Source: "/owner/dev/code/zalki-plugins/" + name, Home: "/owner", Build: []string{"go", "build", "-trimpath", "-o", "plugin", "."}, Run: []string{"plugin"}, Requested: RequestedAccess{Status: true}}
			switch name {
			case "dashboard":
				p.Build = []string{"go", "build", "-mod=readonly", "-trimpath", "-o", "plugin", "."}
			case "arbiter":
				p.Version = "0.3.1"
				p.Requested.Receive = true
			case "spawner":
				p.Requested.Receive, p.Requested.Send = true, true
				p.Build = []string{"go", "build", "-p=1", "-mod=readonly", "-trimpath", "-o", "plugin", "./cmd/spawner"}
				p.Run = []string{"plugin", "serve"}
				p.Candidates = []Target{{reviewActorA, "reviewer-a"}, {reviewActorB, "builder-b"}}
				p.Send = []string{reviewActorA, reviewActorB}
			}
			got, err := RenderInstall(p)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("screen differs from accepted copy: %v\ngot %#v\nwant %#v", err, got, want)
			}
		})
	}
}

// The one-question screen names only the standard access the plugin asked
// for, in every live session.
func TestPluginInstallAccessLine(t *testing.T) {
	lines, err := reviewAccessLines(InstallPlan{Requested: RequestedAccess{Status: true, Receive: true}})
	if err != nil || strings.Join(lines, "\n") != "  see the status of all sessions, now and later\n  get messages that sessions send to it, and answer the sender" {
		t.Fatalf("%q %v", lines, err)
	}
	lines, err = reviewAccessLines(InstallPlan{Requested: RequestedAccess{Status: true}})
	if err != nil || strings.Contains(strings.Join(lines, "\n"), "receive") {
		t.Fatal(lines, err)
	}
}
