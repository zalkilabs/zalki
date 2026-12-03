package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/bus"
)

// attestCalls gives a call its identity from the host. When the call's _meta
// carries a call id that a client adapter declares, core finds the calling
// session from the record the client's hook left for that id. The tool then
// runs with that session's actor and a proof that works only until the call
// ends. The proof travels in the request context and never in the arguments, so
// no error text of the argument checks can show it. The model never sends or
// sees actor or capability, so a call that carries either is refused. A call
// with no declared id is not changed: the capability rules decide it.
func attestCalls(service Bus) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			params, ok := request.GetParams().(*mcp.CallToolParamsRaw)
			if method != "tools/call" || !ok {
				return next(ctx, method, request)
			}
			grant, attested, err := service.AttestCall(params.GetMeta())
			if !attested {
				if refusal := refuseProof(params); refusal != nil {
					return refusal, nil
				}
				return next(ctx, method, request)
			}
			if err != nil {
				return argumentError(err), nil
			}
			defer grant.Release()
			if refusal := addPlaceholders(params, grant.Actor); refusal != nil {
				return refusal, nil
			}
			return next(withGrant(ctx, grant), method, request)
		}
	}
}

// attestedPlaceholder fills the capability argument of an attested call so the
// argument checks and the tool schema, which ask for it, are satisfied. It is no
// secret and no proof: the tool takes the proof from the context.
const attestedPlaceholder = "attested"

type grantKey struct{}

func withGrant(ctx context.Context, grant bus.CallGrant) context.Context {
	return context.WithValue(ctx, grantKey{}, grant)
}

// grantFrom returns the proof of the call that runs in ctx, if the client identified it.
func grantFrom(ctx context.Context) (bus.CallGrant, bool) {
	grant, ok := ctx.Value(grantKey{}).(bus.CallGrant)
	return grant, ok
}

// withProof gives the tool the actor and proof of the call that runs in ctx. A
// call the client did not identify keeps the arguments it came with.
func withProof(ctx context.Context, args toolArgs) toolArgs {
	if grant, attested := grantFrom(ctx); attested {
		args.Actor, args.Capability = grant.Actor, grant.Proof
	}
	return args
}

// addPlaceholders puts the actor and the placeholder into the arguments. It
// refuses a call whose arguments already name an actor or a capability.
// Arguments that are not an object are left for the later checks.
func addPlaceholders(params *mcp.CallToolParamsRaw, actor string) *mcp.CallToolResult {
	arguments := map[string]json.RawMessage{}
	if len(params.Arguments) > 0 && json.Unmarshal(params.Arguments, &arguments) != nil {
		return nil
	}
	if arguments == nil {
		arguments = map[string]json.RawMessage{}
	}
	for _, field := range []string{"actor", "capability"} {
		if _, given := arguments[field]; given {
			return argumentError(errors.New("this client identifies the chat itself: call the tool without actor and capability"))
		}
	}
	arguments["actor"], _ = json.Marshal(actor)
	arguments["capability"], _ = json.Marshal(attestedPlaceholder)
	params.Arguments, _ = json.Marshal(arguments)
	return nil
}

// refuseProof refuses a call that was not identified by its client but sends a
// capability that has the shape of a call proof. A proof is valid only inside
// the call it was made for, never as an argument.
func refuseProof(params *mcp.CallToolParamsRaw) *mcp.CallToolResult {
	var arguments map[string]json.RawMessage
	if json.Unmarshal(params.Arguments, &arguments) != nil {
		return nil
	}
	var capability string
	if json.Unmarshal(arguments["capability"], &capability) != nil || !strings.HasPrefix(capability, bus.CallProofPrefix) {
		return nil
	}
	return argumentError(errors.New("this value is not a capability"))
}
