// Package credential provides opt-in, transport-bound authentication.
// Legacy string context keys are never a source of identity.
package credential

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/url"
	"strings"

	"github.com/mojo-lang/mojo/go/pkg/mojo/core"
	nhttp "github.com/ncraft-io/ncraft/go/pkg/gokit/transport/http"
	"google.golang.org/grpc/metadata"
)

type requestIDKey struct{}
type identityKey[T any] struct{}

func WithRequestID(ctx context.Context) context.Context {
	if RequestID(ctx) != "" {
		return ctx
	}
	return context.WithValue(ctx, requestIDKey{}, rand.Text())
}

func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// Verifier must verify the credential and return a trusted principal. Only an
// explicit authentication rejection maps to 401. Unexpected failures map to 503.
type Verifier[T any] func(context.Context, string) (*T, error)

func Verify[T any](ctx context.Context, verify Verifier[T]) (context.Context, error) {
	ctx = WithRequestID(ctx)
	// A second verification cannot inherit the previous request's authority.
	ctx = context.WithValue(ctx, identityKey[T]{}, (*T)(nil))
	ctx = context.WithValue(ctx, forwardingKey{}, forwarding{})
	if verify == nil {
		return ctx, unavailable()
	}
	raw, err := bearer(ctx)
	if err != nil || raw == "" {
		return ctx, invalid()
	}
	principal, err := verify(ctx, raw)
	if core.IsUnauthenticatedError(err) {
		return ctx, invalid()
	}
	if err != nil || principal == nil {
		return ctx, unavailable()
	}
	if scoped, ok := any(principal).(interface{ CredentialTarget() Target }); ok {
		if target := scoped.CredentialTarget(); target.valid() {
			ctx = context.WithValue(ctx, forwardingKey{}, forwarding{target, raw})
		}
	}
	return context.WithValue(ctx, identityKey[T]{}, principal), nil
}

func Verified[T any](ctx context.Context) (*T, bool) {
	p, ok := ctx.Value(identityKey[T]{}).(*T)
	return p, ok && p != nil
}

// Anonymous requires the absence of credentials, including legacy sources.
func Anonymous(ctx context.Context) error {
	if raw, err := bearer(ctx); err != nil || raw != "" {
		return invalid()
	}
	return nil
}

func invalid() error     { return core.NewUnauthenticatedError("invalid credentials") }
func unavailable() error { return core.NewUnavailableError("authentication unavailable") }

var compactKey = strings.NewReplacer("-", "", "_", "")

func reserved(key string) bool {
	switch compactKey.Replace(strings.ToLower(key)) {
	case "authorization", "accesskey", "accesstoken", "authtoken", "bearertoken", "basictoken", "token", "apikey", "xapikey", "xaccesstoken", "xaccesskey", "xauthtoken", "xforwardedauthorization", "proxyauthorization":
		return true
	}
	return false
}

func bearer(ctx context.Context) (string, error) {
	request, isHTTP := nhttp.RequestFromContext(ctx)
	md, isRPC := metadata.FromIncomingContext(ctx)
	if isHTTP && isRPC {
		return "", invalid()
	}
	var headers map[string][]string
	if isHTTP {
		values, err := url.ParseQuery(request.URL.RawQuery)
		if err != nil {
			return "", invalid()
		}
		for k := range values {
			if reserved(k) {
				return "", invalid()
			}
		}
		headers = request.Header
	} else if isRPC {
		headers = md
	}
	var authorization []string
	for k, values := range headers {
		switch {
		case strings.EqualFold(k, "authorization"):
			authorization = append(authorization, values...)
		case reserved(k):
			return "", invalid()
		case strings.EqualFold(k, "cookie"):
			for _, v := range values {
				cookies, err := http.ParseCookie(v)
				if err != nil {
					return "", invalid()
				}
				for _, c := range cookies {
					if reserved(c.Name) {
						return "", invalid()
					}
				}
			}
		}
	}
	if len(authorization) == 0 {
		return "", nil
	}
	if len(authorization) != 1 {
		return "", invalid()
	}
	scheme, raw, ok := strings.Cut(authorization[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || len(raw) == 0 || len(raw) > 8192 || strings.ContainsAny(raw, ", \t\r\n") {
		return "", invalid()
	}
	return raw, nil
}
