package pluginfeed

import (
	"context"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// ReadRequesterProfileBound observes only the sender of this installation's
// exact unconsumed inbox request. It uses a checked launch, never native keys.
// Consume removes the generation witness; there is no history fallback.
func (s PluginFeed) ReadRequesterProfileBound(ctx context.Context, launch *PluginFeedStatus, message string) (*bus.PluginRequesterProfile, string) {
	if ctx == nil || !model.IsCanonicalUUID(message) || s.checkName() != nil {
		return nil, "invalid_input"
	}
	if code := requesterProfileLaunchCode(ctx, launch); code != "ok" {
		return nil, code
	}
	var result *bus.PluginRequesterProfile
	code := "unavailable"
	err := bus.WithJournalRead(s.store, func(view bus.JournalView) error {
		result, code = requesterProfileBoundAt(ctx, s.pluginFiles, view, launch, message)
		return nil
	})
	if err != nil || ctx.Err() != nil {
		return nil, "unavailable"
	}
	return result, code
}

func requesterProfileAt(s pluginFiles, view bus.JournalView, p pluginRecord, id string, now time.Time) (*bus.PluginRequesterProfile, string) {
	index, err := s.loadPluginInboxIndex(view, p.ID, now)
	if err != nil {
		return nil, "unavailable"
	}
	for _, entry := range index.Entries {
		if entry.ID != id {
			continue
		}
		message, size, err := view.CurrentMessage(id)
		if err != nil || entry.Revision != p.Revision || !pluginInboxRecordMatches(&message, p.ID, entry, size) {
			return nil, "denied"
		}
		if p.Scope != scopeAll {
			return nil, "denied"
		}
		profile, err := view.RequesterProfile(entry.Sender, entry.Generation, p.Name)
		if err != nil {
			if model.ErrorCodeOf(err) == model.CodeConflict {
				return nil, "stale_requester"
			}
			return nil, "unavailable"
		}
		return &profile, "ok"
	}
	return nil, "denied"
}

func requesterProfileLaunchCode(ctx context.Context, launch *PluginFeedStatus) string {
	if ctx.Err() != nil {
		return "unavailable"
	}
	if launch == nil || launch.Launch == nil || !launch.Access.Receive || !launch.Access.RequesterProfile {
		return "denied"
	}
	if launch.Launch.Verify() != nil {
		return "stale_binding"
	}
	return "ok"
}

// Internal read failures become a fixed refusal, without exposing their details.
func requesterProfileBoundAt(ctx context.Context, s pluginFiles, view bus.JournalView, launch *PluginFeedStatus, message string) (*bus.PluginRequesterProfile, string) {
	p, _, err := s.loadPlugin()
	if err != nil || ctx.Err() != nil {
		return nil, "unavailable"
	}
	if code := launchBindingCode(p, launch); code != "ok" {
		return nil, code
	}
	if !p.Access.Receive || !p.Access.RequesterProfile {
		return nil, "denied"
	}
	return requesterProfileAt(s, view, p, message, time.Now().UTC())
}
