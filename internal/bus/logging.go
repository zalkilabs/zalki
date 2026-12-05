package bus

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/logging"
	"github.com/zalkilabs/zalki/internal/model"
)

// Deliberately has no body, capability, name, path, output or free-text error
// fields. Log records are allowlisted metadata, not serialized domain objects.
type eventData struct {
	Actor, Recipient, MessageID, ReplyTo, Generation string
	Agent, HookEvent                                 string
	HookStage, HookPayloadClass                      string
	Status, ReceiptStatus                            model.DeliveryStatus
	State                                            model.SessionState
	Code                                             model.ErrorCode
	DeliveryPath                                     string
	// Foreign lists the checks a refused hook call failed (only words of foreignChecks).
	Foreign  []string
	Err      error
	Duration time.Duration
	Reused   bool
	// Skipped counts records a tolerant scan could not read.
	Skipped int
}

// logEvent writes one log record made only of allowlisted attributes. The
// attributes are always written in this order: ids, actor and recipient, agent
// and hook, statuses, error, then duration and reuse. A nil logger, or a level
// it does not log, does no work.
func (s Store) logEvent(level slog.Level, event string, data eventData) {
	if s.logger == nil || !s.logger.Enabled(context.Background(), level) {
		return
	}
	attrs := make([]slog.Attr, 0, 12)
	attrs = appendIDAttrs(attrs, data)
	attrs = s.appendActorAttrs(attrs, data)
	attrs = s.appendAgentAndHookAttrs(attrs, data)
	attrs = appendStatusAttrs(attrs, data)
	attrs = appendErrorAttrs(attrs, data)
	attrs = appendDurationAndReuseAttrs(attrs, data)
	s.logger.LogAttrs(context.Background(), level, event, attrs...)
}

// appendIDAttrs adds message_id, reply_to and generation, each only if it is a
// UUID, written in lower case.
func appendIDAttrs(attrs []slog.Attr, data eventData) []slog.Attr {
	for _, field := range []struct{ key, value string }{
		{"message_id", data.MessageID}, {"reply_to", data.ReplyTo}, {"generation", data.Generation},
	} {
		if id, err := model.UUID(field.value); err == nil {
			attrs = append(attrs, slog.String(field.key, id))
		}
	}
	return attrs
}

// appendActorAttrs adds actor and recipient, each only as "<kind>:<uuid>" with a
// registered adapter kind, written with a lower-case UUID.
func (s Store) appendActorAttrs(attrs []slog.Attr, data eventData) []slog.Attr {
	for _, field := range []struct{ key, value string }{{"actor", data.Actor}, {"recipient", data.Recipient}} {
		kind, id, ok := strings.Cut(field.value, ":")
		if _, err := s.registry.Lookup(kind); ok && err == nil {
			if canonical, err := model.UUID(id); err == nil {
				attrs = append(attrs, slog.String(field.key, kind+":"+canonical))
			}
		}
	}
	return attrs
}

// appendAgentAndHookAttrs adds agent (a registered kind), hook_event (a
// standard event) and hook_stage (one of a fixed list of words).
func (s Store) appendAgentAndHookAttrs(attrs []slog.Attr, data eventData) []slog.Attr {
	if _, err := s.registry.Lookup(data.Agent); err == nil {
		attrs = append(attrs, slog.String("agent", data.Agent))
	}
	if data.HookEvent == "unknown" || agent.StandardEvents(true)[data.HookEvent] != "" || data.HookEvent == "Activity" {
		attrs = append(attrs, slog.String("hook_event", data.HookEvent))
	}
	if names := knownForeignChecks(data.Foreign); names != "" {
		attrs = append(attrs, slog.String("foreign", names))
	}
	switch data.HookStage {
	case "adapter", "decode", "capture", "event", "normalize", "identity", "owner", "handler", "watch", "approval", "register", "name", "startup", "output", "state", "call":
		attrs = append(attrs, slog.String("hook_stage", data.HookStage))
	}
	switch data.HookPayloadClass {
	case "le_128kib", "128kib_to_8mib", "gt_8mib":
		attrs = append(attrs, slog.String("hook_payload_class", data.HookPayloadClass))
	}
	return attrs
}

// foreignChecks are the only words of a refused hook call that reach the log: "env" (no
// identity variable of the client in the environment), "transcript_path" (no transcript path
// in the hook input), "session" (the chat id of the input is not the one in the environment) and
// "not_listed" (a start from a chat the client does not list as open) and "other_client" (a call that
// another client claims as its own). Nothing the foreign client
// sent is logged.
var foreignChecks = map[string]bool{"env": true, "transcript_path": true, "session": true, "not_listed": true, otherClientCheck: true}

// knownForeignChecks joins the words of foreignChecks in names, each once, in order.
func knownForeignChecks(names []string) string {
	var kept []string
	for _, name := range names {
		if foreignChecks[name] && !slices.Contains(kept, name) {
			kept = append(kept, name)
		}
	}
	return strings.Join(kept, ",")
}

// appendStatusAttrs adds status, receipt_status, state and delivery_path, each only if valid.
func appendStatusAttrs(attrs []slog.Attr, data eventData) []slog.Attr {
	if data.Status.Valid() {
		attrs = append(attrs, slog.String("status", string(data.Status)))
	}
	if data.ReceiptStatus.Valid() {
		attrs = append(attrs, slog.String("receipt_status", string(data.ReceiptStatus)))
	}
	if data.State.Valid() {
		attrs = append(attrs, slog.String("state", string(data.State)))
	}
	switch data.DeliveryPath {
	case "app_server_tool_output", "native_queue_next_turn":
		attrs = append(attrs, slog.String("delivery_path", data.DeliveryPath))
	}
	return attrs
}

// appendErrorAttrs adds error_kind (the class of Err, never its text) and
// error_code. The code is Code, or the code of Err when Code is empty. A code
// outside the known ones is written as "internal"; it does not fall back to Err.
func appendErrorAttrs(attrs []slog.Attr, data eventData) []slog.Attr {
	code := data.Code
	if data.Err != nil {
		if code == "" {
			code = model.ErrorCodeOf(data.Err)
		}
		attrs = append(attrs, slog.String("error_kind", logging.ErrorKind(data.Err)))
	}
	if code != "" {
		switch code {
		case model.CodeInvalidInput, model.CodeInvalidIdentity, model.CodeUnauthorized, model.CodeConflict, model.CodeUnavailable, model.CodeRateLimited, model.CodeNotFound, model.CodeUnsupportedSchema, model.CodeInvalidTransition, model.CodeInternal:
		default:
			code = model.CodeInternal
		}
		attrs = append(attrs, slog.String("error_code", string(code)))
	}
	return attrs
}

// appendDurationAndReuseAttrs adds duration_ms (only above zero), reused
// (only when true) and skipped (only above zero).
func appendDurationAndReuseAttrs(attrs []slog.Attr, data eventData) []slog.Attr {
	if data.Duration > 0 {
		attrs = append(attrs, slog.Int64("duration_ms", data.Duration.Milliseconds()))
	}
	if data.Reused {
		attrs = append(attrs, slog.Bool("reused", true))
	}
	if data.Skipped > 0 {
		attrs = append(attrs, slog.Int("skipped", data.Skipped))
	}
	return attrs
}

func messageEvent(msg model.Message) eventData {
	return eventData{Actor: msg.From, Recipient: msg.To, MessageID: msg.ID, ReplyTo: msg.ReplyTo, Generation: msg.TargetGeneration, Status: msg.Status}
}

func (s Store) logReservation(msg model.Message) {
	level := slog.LevelInfo
	data := messageEvent(msg)
	if msg.Status == model.StatusApprovalBlocked || msg.Status == model.StatusNotSent {
		level = slog.LevelWarn
		data.Code = model.CodeUnavailable
	}
	s.logEvent(level, "message.reserved", data)
}

// ObserveTool is called at the MCP boundary. It logs the call; after a
// successful call it also records the actor on the runtime lease. SDK
// input-schema failures happen before that boundary; request payloads and
// returned content are never logged. Only registered handlers call this
// method, with their declared tool name.
func (s *Service) ObserveTool(name, actor, id string, elapsed time.Duration, err error) {
	level := slog.LevelDebug
	if err != nil {
		level = slog.LevelWarn
	}
	s.Store.logEvent(level, "tool."+name, eventData{Actor: actor, MessageID: id, Duration: elapsed, Err: err})
	if err == nil && s.Runtime != nil {
		s.Runtime.ObserveActor(actor)
	}
}
