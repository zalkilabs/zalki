package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/zalkilabs/zalki/internal/pluginfeed"
	"github.com/zalkilabs/zalki/internal/plugins"
	"github.com/zalkilabs/zalki/internal/pluginui"
)

func (p *pluginInstaller) retainedUpdateAccess() pluginfeed.PluginAccess {
	a := p.update.Access
	a.RequesterProfile = false
	m := p.source.Manifest.Access
	var old plugins.InstallAccess
	// Receipts have already been strictly validated by the package-owned read.
	_ = json.Unmarshal(p.update.Install.Access, &old)
	a.Status, a.Receive = a.Status && m.Status && old.Status, a.Receive && m.Receive && old.Receive
	a.Send, a.Read = slices.Clone(a.Send), slices.Clone(a.Read)
	if !m.Send || !old.Send {
		a.Send = nil
	}
	if !m.Read || !old.Read {
		a.Read = nil
	}
	return a
}

func (p *pluginInstaller) reviewUpdate() (pluginfeed.PluginAccess, bool, error) {
	p.terminalReviewed = false
	a := p.retainedUpdateAccess()
	m := p.source.Manifest.Access
	if p.flags.yes {
		return p.reviewUpdateYes(a)
	}
	choice, restore := installTerminal(p.cmd.InOrStdin())
	defer func() { restore() }()
	if choice == installNoTerminal {
		return a, false, errors.New("review this update in your own terminal; --yes permits only unchanged standard access")
	}
	input := newContextReader(p.cmd.Context(), p.cmd.InOrStdin())
	input.maxRead = 1
	keys := bufio.NewReader(input)
	var targets []pluginui.Target
	if m.Send || m.Read {
		var err error
		targets, err = p.reviewTargets()
		if err != nil {
			return a, false, err
		}
		restore()
		restore = func() {}
		for _, kind := range []struct {
			name      string
			requested bool
			ids       *[]string
		}{{"SEND", m.Send, &a.Send}, {"READ", m.Read, &a.Read}} {
			if !kind.requested {
				continue
			}
			ids, ok, err := p.pickUpdateKind(keys, kind.name, targets, *kind.ids)
			if err != nil || !ok {
				return a, false, p.reviewReadError(err)
			}
			*kind.ids = ids
		}
		choice, restore = installTerminal(p.cmd.InOrStdin())
		if choice == installNoTerminal {
			return a, false, errors.New("the review terminal is no longer available")
		}
	}
	return p.confirmUpdate(keys, choice == installRawKeys, a, targets)
}

func (p *pluginInstaller) reviewUpdateYes(a pluginfeed.PluginAccess) (pluginfeed.PluginAccess, bool, error) {
	m := p.source.Manifest.Access
	var old plugins.InstallAccess
	if err := json.Unmarshal(p.update.Install.Access, &old); err != nil {
		return a, false, err
	}
	if m != old || m.Send || m.Read || p.update.Access.RequesterProfile || len(p.update.Access.Send)+len(p.update.Access.Read) != 0 || a.Status != p.update.Access.Status || a.Receive != p.update.Access.Receive {
		return a, false, errors.New("--yes requires unchanged declared and granted standard access; run this update in your own terminal")
	}
	if !validReviewHash(p.flags.tree) || p.flags.tree != p.source.TreeSHA256 || !p.flags.allowUnsandboxed {
		return a, false, errors.New("--yes needs the matching --tree-sha256 and --allow-unsandboxed")
	}
	lines, err := p.updateReviewLines(a, nil)
	if err == nil {
		lines[len(lines)-1] = "Accepted by --yes (unchanged standard access)."
		err = p.writeReview(lines)
	}
	return a, err == nil, err
}

func (p *pluginInstaller) confirmUpdate(keys *bufio.Reader, raw bool, a pluginfeed.PluginAccess, targets []pluginui.Target) (pluginfeed.PluginAccess, bool, error) {
	m := p.source.Manifest.Access
	for range 16 {
		lines, err := p.updateReviewLines(a, targets)
		if err != nil {
			return a, false, err
		}
		if err := p.writeReview(lines); err != nil {
			return a, false, err
		}
		answer, err := pluginui.ReadUpdateAnswer(keys, raw)
		if err != nil {
			return a, false, p.reviewReadError(err)
		}
		switch answer {
		case "y", "yes":
			p.terminalReviewed = true
			return a, true, p.warnEmptyExtended(a)
		case "s":
			if m.Status {
				a.Status = !a.Status
			}
		case "r":
			if m.Receive {
				a.Receive = !a.Receive
			}
		case "", "n", "no", "q", "c", "cancel":
			return a, false, nil
		}
	}
	return a, false, nil
}

func (p *pluginInstaller) pickUpdateKind(keys *bufio.Reader, kind string, targets []pluginui.Target, kept []string) ([]string, bool, error) {
	var current []string
	for _, id := range kept {
		if slices.ContainsFunc(targets, func(target pluginui.Target) bool { return target.ID == id }) {
			current = append(current, id)
		}
	}
	rows, err := pluginui.RenderCandidates(targets)
	if err != nil {
		return nil, false, err
	}
	if err := p.say("%s targets (blank keeps %s; - removes all; select #row, @actorID or unique name):\n%s\n", kind, pluginui.ExactTargets(current), strings.Join(rows, "\n")); err != nil {
		return nil, false, err
	}
	for range 3 {
		line, complete, err := pluginui.ReadLine(keys, 4096)
		if err != nil || !complete {
			return nil, false, err
		}
		if strings.TrimSpace(line) == "" {
			return current, true, nil
		}
		if strings.TrimSpace(line) == "-" {
			return nil, true, nil
		}
		ids, err := pluginui.PickTargets(line, targets)
		if err == nil {
			return ids, true, nil
		}
		if err := p.say("%s\n", err.Error()); err != nil {
			return nil, false, err
		}
	}
	return nil, false, nil
}

func (p *pluginInstaller) updateReviewLines(a pluginfeed.PluginAccess, targets []pluginui.Target) ([]string, error) {
	receipt := p.update.Install
	var old plugins.InstallAccess
	if err := json.Unmarshal(receipt.Access, &old); err != nil {
		return nil, err
	}
	return pluginui.RenderUpdate(pluginui.UpdatePlan{
		Install: p.reviewPlan(a, targets),
		Enabled: enabledText(p.update.Enabled), Scope: pluginScopeText(p.update.Scope),
		TreeSHA256: p.source.TreeSHA256, Status: a.Status, Receive: a.Receive,
		Previous: pluginui.PreviousInstall{
			Requested: pluginui.RequestedAccess{Status: old.Status, Receive: old.Receive, Send: old.Send, Read: old.Read},
			Status:    p.update.Access.Status, Receive: p.update.Access.Receive, Send: p.update.Access.Send, Read: p.update.Access.Read,
			Source: receipt.Source, Build: receipt.Build, TreeSHA256: receipt.TreeSHA256, PinSHA256: receipt.ArtifactSHA256,
		},
	})
}
