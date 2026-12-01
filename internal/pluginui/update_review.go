package pluginui

import (
	"fmt"
	"slices"
	"strconv"
)

const updateQuestion = "Update with these choices? [y/N; s=toggle STATUS, r=toggle RECEIVE] "

// UpdatePlan is the presentation snapshot for an update. The command resolves
// scope, verifies the receipts and validates the choice before committing.
type UpdatePlan struct {
	Install         InstallPlan
	Enabled, Scope  string
	Previous        PreviousInstall
	TreeSHA256      string
	Status, Receive bool
}

// PreviousInstall is the installed snapshot shown alongside the proposed update.
type PreviousInstall struct {
	Requested                     RequestedAccess
	Status, Receive               bool
	Send, Read, Build             []string
	Source, TreeSHA256, PinSHA256 string
}

// RenderUpdate renders the new review and the differences from the installed plugin.
func RenderUpdate(plan UpdatePlan) ([]string, error) {
	p, old := plan.Install, plan.Previous
	lines := []string{fmt.Sprintf("Update %q (%s %s, author's claim); keeps identity/data; stays %s", p.Name, reviewText(p.ID), reviewText(p.Version), plan.Enabled)}
	for _, kind := range []updateAccessDiff{
		{"STATUS", old.Status, plan.Status, p.Requested.Status, old.Requested.Status, nil, nil},
		{"RECEIVE", old.Receive, plan.Receive, p.Requested.Receive, old.Requested.Receive, nil, nil},
		{"SEND", false, false, p.Requested.Send, old.Requested.Send, old.Send, p.Send},
		{"READ", false, false, p.Requested.Read, old.Requested.Read, old.Read, p.Read},
	} {
		line, err := kind.line(p.Candidates, plan.Scope)
		if err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	source := reviewSource(p.Source, p.Home)
	if p.Source != old.Source {
		source = reviewSource(old.Source, p.Home) + " -> " + source + " (moved)"
	}
	build := reviewBuildLine(p)
	if !slices.Equal(p.Build, old.Build) {
		build += " Was: " + reviewArgv(old.Build)
	}
	lines = append(lines,
		fmt.Sprintf("Source: %s; snapshot %s -> %s; pin %s -> checked after build", source, old.TreeSHA256[:12], plan.TreeSHA256[:12], old.PinSHA256[:12]),
		"It runs as you, with no sandbox. It can do anything your user can do.",
		build,
		updateQuestion,
	)
	return lines, nil
}

type updateAccessDiff struct {
	name                            string
	was, now, requested, previously bool
	before, after                   []string
}

func (kind updateAccessDiff) line(targets []Target, scope string) (string, error) {
	before, after := strconv.FormatBool(kind.was), strconv.FormatBool(kind.now)
	if kind.name == "SEND" || kind.name == "READ" {
		before = ExactTargets(kind.before)
		var err error
		after, err = reviewTargetLabels(kind.after, targets)
		if err != nil {
			return "", err
		}
	} else {
		after += " (scope " + scope + ")"
	}
	label := ""
	switch {
	case !kind.requested && (kind.previously || kind.was || len(kind.before) > 0):
		label = " (removed)"
	case kind.requested && !kind.previously:
		label = " (NEW request; starts unselected)"
	case slices.ContainsFunc(kind.before, func(id string) bool { return !slices.Contains(kind.after, id) }):
		label = " (removed targets)"
	}
	return kind.name + ": " + before + " -> " + after + label, nil
}
