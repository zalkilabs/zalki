package mcpserver

import (
	"context"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zalkilabs/zalki/internal/model"
)

type handledKey struct{}

// toolStarts records that a call reached its tool, which logs its own result,
// and gives the time the tool started.
func toolStarts(ctx context.Context) time.Time {
	if handled, ok := ctx.Value(handledKey{}).(*bool); ok {
		*handled = true
	}
	return time.Now()
}

// logRefusals logs a tool call that was refused before it reached its tool, by an
// identity check, an argument check or the schema. The line names the tool and
// the error code only: the arguments and the refusal text come from the caller.
func logRefusals(service Bus, definitions []toolSpec) mcp.Middleware {
	known := map[string]bool{}
	for _, definition := range definitions {
		known[definition.name] = true
	}
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			params, ok := request.GetParams().(*mcp.CallToolParamsRaw)
			if method != "tools/call" || !ok {
				return next(ctx, method, request)
			}
			handled, started := false, time.Now()
			result, err := next(context.WithValue(ctx, handledKey{}, &handled), method, request)
			if refusal := refusalOf(result, err); refusal != nil && !handled {
				name := params.Name
				if !known[name] {
					name = "unknown"
				}
				service.ObserveTool(name, "", "", time.Since(started), model.NewError(refusalCode(refusal), "refused before the tool ran"))
			}
			return result, err
		}
	}
}

// refusalOf is the error of a call that ended in one, as a protocol error or as an
// error result.
func refusalOf(result mcp.Result, err error) error {
	if err != nil {
		return err
	}
	tool, ok := result.(*mcp.CallToolResult)
	if !ok || tool == nil || !tool.IsError {
		return nil
	}
	if cause := tool.GetError(); cause != nil {
		return cause
	}
	return errors.New("refused")
}

// refusalCode keeps the code of a coded error. The argument and schema checks
// have none: what they refuse is invalid input.
func refusalCode(err error) model.ErrorCode {
	if code := model.ErrorCodeOf(err); code != model.CodeInternal {
		return code
	}
	var coded *model.Error
	if errors.As(err, &coded) {
		return model.CodeInternal
	}
	return model.CodeInvalidInput
}
