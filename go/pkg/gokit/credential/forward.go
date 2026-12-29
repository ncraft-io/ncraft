package credential

import (
	"context"
	"net/http"
	"strings"

	"github.com/mojo-lang/mojo/go/pkg/mojo/core"
	"google.golang.org/grpc/metadata"
)

// Target is supplied by the verifier from trusted deployment metadata.
// Callers must resolve the actual destination from their own service registry.
type Target struct{ Service, Audience, Environment string }

func (t Target) valid() bool {
	for _, s := range []string{t.Service, t.Audience, t.Environment} {
		if s == "" || strings.ContainsAny(s, "* \t\r\n,\x00") {
			return false
		}
	}
	return true
}

type forwardingKey struct{}
type forwarding struct {
	target Target
	token  string
}

// ForwardHTTP returns a fresh allowlist. Never merge arbitrary inbound headers.
func ForwardHTTP(ctx context.Context, target Target) (http.Header, error) {
	f, _ := ctx.Value(forwardingKey{}).(forwarding)
	if f.token == "" || f.target != target {
		return nil, core.NewPermissionDeniedError("credential target not allowed")
	}
	return http.Header{"Authorization": {"Bearer " + f.token}, "X-Request-Id": {RequestID(ctx)}}, nil
}

// ForwardGRPC replaces outgoing metadata, including any earlier authorization.
func ForwardGRPC(ctx context.Context, target Target) (context.Context, error) {
	h, err := ForwardHTTP(ctx, target)
	if err != nil {
		return nil, err
	}
	return metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", h.Get("Authorization"), "x-request-id", RequestID(ctx))), nil
}
