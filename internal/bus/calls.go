package bus

// CallProofPrefix starts every call proof. A proof is accepted only from the
// call it was made for, so a value with this prefix is never a valid
// capability argument.
const CallProofPrefix = "call-"

// CallGrant is the proof of one tool call. It lives in memory of this process
// and works only until Release is called.
type CallGrant struct {
	Actor   string
	Proof   string
	Release func()
}
