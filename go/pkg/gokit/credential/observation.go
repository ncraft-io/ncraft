package credential

import (
	"context"
	"errors"
	"net/http"

	"github.com/mojo-lang/mojo/go/pkg/mojo/core"
	"google.golang.org/grpc/codes"
)

// Failure contains only bounded reason codes and a locally assigned correlation ID.
type Failure struct{ RequestID, Reason string }
type AuditHook func(context.Context, Failure) error

func ObserveFailure(ctx context.Context, err error, hook AuditHook) error {
	if err == nil || hook == nil {
		return nil
	}
	ctx = WithRequestID(ctx)
	return hook(ctx, Failure{RequestID: RequestID(ctx), Reason: Reason(err)})
}

func Reason(err error) string {
	if err == nil {
		return "ok"
	}
	var status interface{ StatusCode() int }
	if errors.As(err, &status) {
		switch status.StatusCode() {
		case http.StatusBadRequest:
			return "invalid_request"
		case http.StatusUnauthorized:
			return "unauthenticated"
		case http.StatusForbidden:
			return "permission_denied"
		case http.StatusNotFound:
			return "not_found"
		case http.StatusConflict:
			return "conflict"
		case http.StatusPreconditionRequired:
			return "step_up_required"
		case http.StatusTooManyRequests:
			return "rate_limited"
		case http.StatusServiceUnavailable:
			return "unavailable"
		}
	}
	return "internal"
}

// PublicError preserves the registered status and drops the original
// message and details. Parser and driver errors may contain raw input.
func PublicError(err error) *core.Error {
	if err == nil {
		return nil
	}
	if e := core.AsError(err); e != nil && e.Code != nil && e.StatusCode() >= 400 && e.StatusCode() < 600 {
		return core.NewError(e.Code, "%s", Reason(err))
	}
	return core.AsError(core.NewInternalError("internal"))
}

func GRPCCode(status int) codes.Code {
	switch status {
	case 400:
		return codes.InvalidArgument
	case 401:
		return codes.Unauthenticated
	case 403:
		return codes.PermissionDenied
	case 404:
		return codes.NotFound
	case 428:
		return codes.FailedPrecondition
	case 409:
		return codes.AlreadyExists
	case 429:
		return codes.ResourceExhausted
	case 503:
		return codes.Unavailable
	}
	return codes.Internal
}
