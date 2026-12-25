package bus

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"

	"github.com/zalkilabs/zalki/internal/model"
)

// PluginSendRequest is one send by an enabled plugin. The host fills
// Installation and Name from its checked binding, never from the child.
type PluginSendRequest struct {
	Installation, Name        string
	ClientMessageID, To, Body string
	// ReplyTo names the message this send answers. Empty means a send that
	// nobody asked for, which needs the extended send grant.
	ReplyTo string
}

// pluginSendAdmit checks the send grant for one exact recipient. It runs under
// the journal lock before any session lookup, so a refusal reveals nothing.
// messageID is the ID the send will have. The returned record runs in the same
// lock BEFORE a new message is stored (never for a retry of a stored one), so
// a failed count stores nothing: the limit fails closed.
type pluginSendAdmit func(view JournalView, stateDir, installation, to, replyTo, messageID string) (record func() error, revision string, err error)

// pluginMessageID maps one client ID to one record forever. Messages are never
// deleted, so a retry with the same client ID can never send twice.
func pluginMessageID(installation, clientID string) string {
	return derivedID("zalki/plugin-send/v1", installation, clientID)
}

// SendFromPlugin stores a plugin message and delivers it on the native path:
// flood quota, approval hold and the recipient's own transport.
func (s *Service) SendFromPlugin(ctx context.Context, request PluginSendRequest) (result model.Message, err error) {
	defer func() {
		if err != nil {
			s.Store.logEvent(slog.LevelWarn, "message.send_failed", eventData{Actor: "plugin:" + request.Installation, Recipient: request.To, Err: err})
		}
	}()
	if !model.IsCanonicalUUID(request.Installation) || !model.ValidKind(request.Name) || !validClientMessageID(request.ClientMessageID) || (request.ReplyTo != "" && !model.IsCanonicalUUID(request.ReplyTo)) {
		return model.Message{}, model.NewError(model.CodeInvalidInput, "invalid plugin send request")
	}
	if err := model.ValidateMessageBody(request.Body, ""); err != nil {
		return model.Message{}, err
	}
	admit := s.PluginSend
	if admit == nil {
		return model.Message{}, model.NewError(model.CodeUnauthorized, "plugin send unavailable")
	}
	var msg model.Message
	var target model.Session
	var fresh bool
	err = WithJournalWrite(s.Store, func(view JournalView) error {
		msg, target, fresh, err = reserveAdmittedPluginMessage(s.Store, view, request, admit)
		return err
	})
	if err != nil {
		return model.Message{}, err
	}
	if !fresh {
		return msg, nil
	}
	return s.deliverReserved(ctx, msg, target)
}

// reservePluginMessage runs under the journal lock after the grant check.
// fresh reports that the new message is ready for delivery now.
func reservePluginMessage(s Store, request PluginSendRequest, revision string, targetRead *pluginTargetRead) (message model.Message, target model.Session, fresh bool, err error) {
	from := "plugin:" + request.Installation
	id := pluginMessageID(request.Installation, request.ClientMessageID)
	old, err := s.message(id)
	if err == nil {
		if old.From != from || old.To != request.To || old.Body != request.Body || old.ReplyTo != request.ReplyTo || old.Kind != "" {
			return message, target, false, model.NewError(model.CodeConflict, "client message ID already used with different contents")
		}
		return old, target, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return message, target, false, err
	}
	if err := checkAdmissionBody(request.Body, s.maxBodyBytes); err != nil {
		return message, target, false, err
	}
	if err := model.ValidateSessionAddress(request.To); err != nil {
		return message, target, false, err
	}
	target, err = pluginReservationTarget(targetRead)
	if err != nil {
		return message, target, false, err
	}
	if err := validateReservationTargetState(s, target, from, ""); err != nil {
		return message, target, false, err
	}

	at := model.Timestamp()
	message = model.Message{PluginBinding: revision, Schema: recordSchema, ID: id, From: from, FromName: request.Name, FromLabel: model.PluginLabel, To: target.ID, Body: request.Body, ReplyTo: request.ReplyTo, TargetGeneration: target.Generation, CreatedAt: at, Status: model.StatusAttempting, History: model.OpenHistory(at)}
	if err := prepareReservation(s, &message, target); err != nil {
		return message, target, false, err
	}
	if err := approvals(s).saveReservation(message); err != nil {
		return message, target, false, err
	}
	s.logReservation(message)
	return message, target, target.State != model.StateApproval, nil
}

// validClientMessageID accepts 1-64 ASCII letters, digits, '_' or '-'.
func validClientMessageID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

// One authoritative result crosses the allowance callback. A later transient
// read cannot newly discover a held Grok target after the allowance was debited.
type pluginTargetRead struct {
	session model.Session
	err     error
}

func preflightPluginAdmission(s Store, to string) (pluginTargetRead, error) {
	if err := replaceFence(s, to); err != nil {
		return pluginTargetRead{}, err // A new request to a replaced chat debits and reserves nothing.
	}
	target, err := s.session(to)
	read := pluginTargetRead{target, err}
	if errors.Is(err, os.ErrNotExist) {
		return read, nil
	} // Preserve genuine missing-target reservation semantics.
	if err != nil {
		if strings.HasPrefix(to, "grok:") {
			return read, admissionFailure("evidence_unavailable", err)
		}
		return read, err
	}
	if target.Kind == "grok" && !target.Retired && s.sessionLiveness(target) != model.LivenessExited {
		if err := checkDestinationAdmission(s, target); err != nil {
			return read, err
		}
	}
	return read, nil
}

func reserveAdmittedPluginMessage(s Store, view JournalView, request PluginSendRequest, admit pluginSendAdmit) (model.Message, model.Session, bool, error) {
	id := pluginMessageID(request.Installation, request.ClientMessageID)
	record, revision, err := admit(view, s.dir, request.Installation, request.To, request.ReplyTo, id)
	if err != nil {
		return model.Message{}, model.Session{}, false, err
	}
	if _, err := s.message(id); err == nil {
		return reservePluginMessage(s, request, revision, nil)
	} else if !errors.Is(err, os.ErrNotExist) {
		return model.Message{}, model.Session{}, false, err
	}
	target, err := preflightPluginAdmission(s, request.To)
	if err != nil {
		return model.Message{}, model.Session{}, false, err
	}
	if err := record(); err != nil {
		return model.Message{}, model.Session{}, false, err
	}
	return reservePluginMessage(s, request, revision, &target)
}

func pluginReservationTarget(targetRead *pluginTargetRead) (model.Session, error) {
	if targetRead == nil {
		return model.Session{}, model.NewError(model.CodeUnavailable, "recipient snapshot unavailable")
	}
	target := targetRead.session
	if errors.Is(targetRead.err, os.ErrNotExist) {
		return target, model.NewError(model.CodeUnavailable, "recipient is not registered")
	}
	if targetRead.err != nil {
		return target, targetRead.err
	}
	return target, nil
}
