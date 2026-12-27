package model

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"time"
)

// FloodRetryError reports a quota refusal with its rounded wait and UTC retry time.
func FloodRetryError(scope, target string, now, retry time.Time) error {
	wait := retry.Sub(now).Round(time.Second)
	if wait < retry.Sub(now) {
		wait += time.Second
	}
	return NewError(CodeRateLimited, "rate limited: %s to %s; retry in %s (at %s); wait or reply less often", scope, target, wait, retry.UTC().Format(time.RFC3339Nano))
}

// DefaultFloodPairPerHour and DefaultFloodInboundPerHour are the most messages in one hour that a
// session takes from one sender and from all senders when no setting says otherwise.
const (
	DefaultFloodPairPerHour    = 120
	DefaultFloodInboundPerHour = 400
)

// MaxFloodPairPerHour and MaxFloodInboundPerHour are the most a setting may raise those limits to.
// The quota of a session is one state record that lists every arrival of the last hour, and a
// record may not be larger than the state reader accepts: raise a maximum only together with a
// check that the largest possible record still fits.
const (
	MaxFloodPairPerHour    = 600
	MaxFloodInboundPerHour = 600
)

// FloodLimits are the hourly limits in use. A zero or out of range value means the default.
// NameKeys adds the name of the setting to a refusal by an hourly limit.
type FloodLimits struct {
	PairPerHour, InboundPerHour int
	NameKeys                    bool
}

func (limits FloodLimits) inRange() FloodLimits {
	if limits.PairPerHour <= 0 || limits.PairPerHour > MaxFloodPairPerHour {
		limits.PairPerHour = DefaultFloodPairPerHour
	}
	if limits.InboundPerHour <= 0 || limits.InboundPerHour > MaxFloodInboundPerHour {
		limits.InboundPerHour = DefaultFloodInboundPerHour
	}
	return limits
}

// hourlyReason names a limit that refused a send: its size and, when asked, the setting that holds it.
func hourlyReason(limits FloodLimits, scope string, limit int, detail, key string) string {
	if limits.NameKeys {
		detail += ", " + key
	}
	return fmt.Sprintf("%s hourly cap (%d/hour%s)", scope, limit, detail)
}

const (
	floodPairBurst        = 12
	floodPairPerMinute    = 12
	floodInboundBurst     = 48
	floodInboundPerMinute = 40
	floodSenderTTL        = time.Minute
)

// FloodBucket records a token balance and its refill watermark.
type FloodBucket struct {
	Tokens float64   `json:"tokens"`
	At     time.Time `json:"at"`
}

// FloodArrival records one precommit quota reservation within the hourly window.
type FloodArrival struct {
	ID     string    `json:"id"`
	Sender string    `json:"sender"`
	At     time.Time `json:"at"`
}

// FloodState contains quota values without the host's persistence header.
type FloodState struct {
	Inbound FloodBucket            `json:"inbound"`
	Senders map[string]FloodBucket `json:"senders"`
	Recent  []FloodArrival         `json:"recent"`
}

// NewFloodState initializes quota using the supplied clock, without reading it.
func NewFloodState(now time.Time) FloodState {
	return FloodState{Inbound: FloodBucket{Tokens: floodInboundBurst, At: now}, Senders: map[string]FloodBucket{}}
}

// ValidHeader checks the inbound bucket and sender-map presence only.
// Arrival and sender-entry validation retains its ordered place in admission.
func (state FloodState) ValidHeader() bool {
	return state.Inbound.valid(floodInboundBurst) && state.Senders != nil
}

// FloodAdmission is a quota decision for the host to apply under its lock.
// Next is meaningful only when Changed is true. An exact retry has neither
// Changed nor Code. A refusal's Reason is fixed text, or the limiting scope
// when Code is CodeRateLimited; RetryAt then gives the exact retry instant.
type FloodAdmission struct {
	Next    FloodState
	Changed bool
	Code    ErrorCode
	Reason  string
	RetryAt time.Time
}

// DecideFloodAdmission evaluates a header-validated quota without changing it.
// It reads no clock or external state. Successful output owns its map and slice;
// retries and refusals return no candidate. The host retains error formatting,
// persistence and the transaction that reserves quota before message intent.
func DecideFloodAdmission(state FloodState, limits FloodLimits, senderID, messageID string, now time.Time) FloodAdmission {
	if now.Before(state.Inbound.At) {
		now = state.Inbound.At
	}
	if len(state.Recent) > MaxFloodInboundPerHour {
		return FloodAdmission{Code: CodeInvalidInput, Reason: "invalid hourly flood quota state"}
	}
	state.Senders = maps.Clone(state.Senders)
	state.Recent = slices.Clone(state.Recent)
	replay, decision, stopped := replayFloodArrivals(state, senderID, messageID, now)
	if stopped {
		return decision
	}
	state.Recent = replay.recent
	if refusal, refused := replay.hourlyRefusal(limits.inRange()); refused {
		return refusal
	}
	for actor, bucket := range state.Senders {
		if !bucket.valid(floodPairBurst) {
			return FloodAdmission{Code: CodeInvalidInput, Reason: "invalid sender flood quota state"}
		}
		// A minute of inactivity fully refills a pair, bounding the map.
		if now.Sub(bucket.At) >= floodSenderTTL {
			delete(state.Senders, actor)
		}
	}
	return state.reserveTokens(senderID, messageID, now)
}

type floodReplay struct {
	recent []FloodArrival
	// pair holds the times of this sender's arrivals, oldest first.
	pair []time.Time
}

// hourlyRefusal says whether an hourly limit is reached. After a limit was lowered more arrivals
// than it allows may be on record, so a send fits again only when all but limit-1 of them are an
// hour old. With both limits reached, the later time is the one to wait for.
func (replay floodReplay) hourlyRefusal(limits FloodLimits) (FloodAdmission, bool) {
	var refusal FloodAdmission
	if over := len(replay.pair) - limits.PairPerHour; over >= 0 {
		refusal = FloodAdmission{Code: CodeRateLimited, Reason: hourlyReason(limits, "pair", limits.PairPerHour, "", "sends.per_pair_per_hour"), RetryAt: replay.pair[over].Add(time.Hour)}
	}
	if over := len(replay.recent) - limits.InboundPerHour; over >= 0 {
		if at := replay.recent[over].At.Add(time.Hour); at.After(refusal.RetryAt) {
			refusal = FloodAdmission{Code: CodeRateLimited, Reason: hourlyReason(limits, "inbound", limits.InboundPerHour, ", all senders", "sends.per_receiver_per_hour"), RetryAt: at}
		}
	}
	return refusal, refusal.Code != ""
}

// A matching reservation returns before later arrivals are validated.
// This precedence is characterized, not endorsed.
func replayFloodArrivals(state FloodState, senderID, messageID string, now time.Time) (floodReplay, FloodAdmission, bool) {
	replay := floodReplay{recent: state.Recent[:0]}
	var previous time.Time
	for _, arrival := range state.Recent {
		if arrival.At.IsZero() || arrival.At.Before(previous) || arrival.At.After(state.Inbound.At) {
			return replay, FloodAdmission{Code: CodeInvalidInput, Reason: "invalid flood quota arrival time"}, true
		}
		previous = arrival.At
		if now.Sub(arrival.At) >= time.Hour {
			continue
		}
		replay.recent = append(replay.recent, arrival)
		if arrival.ID == messageID {
			if arrival.Sender != senderID {
				return replay, FloodAdmission{Code: CodeConflict, Reason: "message UUID already reserved by another sender"}, true
			}
			return replay, FloodAdmission{}, true
		}
		if arrival.Sender != senderID {
			continue
		}
		replay.pair = append(replay.pair, arrival.At)
	}
	return replay, FloodAdmission{}, false
}

func (state FloodState) reserveTokens(senderID, messageID string, now time.Time) FloodAdmission {
	pair, ok := state.Senders[senderID]
	if !ok {
		pair = FloodBucket{Tokens: floodPairBurst, At: now}
	}
	pair = pair.refill(now, floodPairBurst, floodPairPerMinute)
	inbound := state.Inbound.refill(now, floodInboundBurst, floodInboundPerMinute)
	if pair.Tokens < 1 {
		return FloodAdmission{Code: CodeRateLimited, Reason: fmt.Sprintf("pair short bucket (%d burst, %d/minute refill)", floodPairBurst, floodPairPerMinute), RetryAt: pair.nextToken(floodPairPerMinute)}
	}
	if inbound.Tokens < 1 {
		return FloodAdmission{Code: CodeRateLimited, Reason: fmt.Sprintf("inbound short bucket (%d burst, %d/minute refill, all senders)", floodInboundBurst, floodInboundPerMinute), RetryAt: inbound.nextToken(floodInboundPerMinute)}
	}
	pair.Tokens--
	inbound.Tokens--
	state.Senders[senderID], state.Inbound = pair, inbound
	state.Recent = append(state.Recent, FloodArrival{ID: messageID, Sender: senderID, At: now})
	return FloodAdmission{Next: state, Changed: true}
}

func (b FloodBucket) valid(burst int) bool {
	return !b.At.IsZero() && !math.IsNaN(b.Tokens) && b.Tokens >= 0 && b.Tokens <= float64(burst)
}

func (b FloodBucket) refill(now time.Time, burst, perMinute int) FloodBucket {
	// A clock rollback cannot grant tokens or move the refill watermark back.
	if now.After(b.At) {
		b.Tokens = math.Min(float64(burst), b.Tokens+now.Sub(b.At).Minutes()*float64(perMinute))
		b.At = now
	}
	return b
}

func (b FloodBucket) nextToken(perMinute int) time.Time {
	return b.At.Add(time.Duration(math.Ceil((1 - b.Tokens) * float64(time.Minute) / float64(perMinute))))
}
