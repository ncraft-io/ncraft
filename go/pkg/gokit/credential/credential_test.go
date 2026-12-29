package credential_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mojo-lang/mojo/go/pkg/mojo/core"
	"github.com/ncraft-io/ncraft/go/pkg/gokit/credential"
	nhttp "github.com/ncraft-io/ncraft/go/pkg/gokit/transport/http"
	"google.golang.org/grpc/metadata"
)

type subject struct{ id string }

func TestStrictVerification(t *testing.T) {
	ctx := context.Background()
	const auth = "Bearer marker"
	httpCtx := func(query string, headers ...string) context.Context {
		r := httptest.NewRequest("GET", "/me"+query, nil)
		for i := 0; i < len(headers); i += 2 {
			r.Header.Add(headers[i], headers[i+1])
		}
		return nhttp.RequestToContext(ctx, r)
	}
	rpc := func(kv ...string) context.Context { return metadata.NewIncomingContext(ctx, metadata.Pairs(kv...)) }
	calls := 0
	verify := func(ctx context.Context, raw string) (*subject, error) {
		calls++
		if raw != "marker" {
			t.Fatal("unexpected input")
		}
		return &subject{"alice"}, nil
	}
	for _, bad := range []context.Context{
		ctx, context.WithValue(ctx, "bearer_token", "marker"), rpc("jwt:subject", "alice"),
		rpc("authorization", auth, "authorization", auth), rpc("authorization", auth, "auth_token", "marker"),
		rpc("authorization", "marker"), rpc("authorization", "Bearer "), rpc("authorization", "Bearer marker,another"),
		httpCtx("?access_key=marker", "Authorization", auth), httpCtx("?accessToken=marker"), httpCtx("?token=%zz", "Authorization", auth),
		httpCtx("", "Authorization", auth, "authorization", auth), httpCtx("", "Authorization", auth, "Cookie", "auth_token=marker"),
		httpCtx("", "X-Api-Key", "marker", "Authorization", auth), httpCtx("", "Authorization", "Basic marker"),
		metadata.NewIncomingContext(httpCtx("", "Authorization", auth), metadata.Pairs("authorization", auth)),
	} {
		got, err := credential.Verify(bad, verify)
		if !core.IsUnauthenticatedError(err) || calls != 0 || strings.Contains(err.Error(), "marker") {
			t.Fatal("invalid input reached verifier or escaped")
		}
		if _, ok := credential.Verified[subject](got); ok {
			t.Fatal("unverified identity")
		}
	}
	for _, good := range []context.Context{rpc("authorization", auth), httpCtx("", "Authorization", auth, "Cookie", "theme=light")} {
		if err := credential.Anonymous(good); err == nil {
			t.Fatal("credentials on anonymous operation")
		}
		got, err := credential.Verify(good, verify)
		if err != nil {
			t.Fatal(err)
		}
		p, ok := credential.Verified[subject](got)
		if !ok || p.id != "alice" || credential.RequestID(got) == "" {
			t.Fatal("missing authenticated context")
		}
	}
	if calls != 2 {
		t.Fatal("wrong verification count")
	}
	for _, v := range []credential.Verifier[subject]{nil, func(context.Context, string) (*subject, error) { return nil, errors.New("marker") }, func(context.Context, string) (*subject, error) { return nil, nil }} {
		got, err := credential.Verify(rpc("authorization", auth), v)
		if !core.IsUnavailableError(err) || strings.Contains(err.Error(), "marker") {
			t.Fatal("dependency failure was not sanitized")
		}
		called := false
		if e := credential.ObserveFailure(got, err, func(ctx context.Context, f credential.Failure) error {
			called = true
			if f.Reason != "unavailable" || f.RequestID != credential.RequestID(got) {
				t.Fatal("wrong audit metadata")
			}
			return nil
		}); e != nil || !called {
			t.Fatal("missing audit hook")
		}
	}
}

func TestPublicErrorCategories(t *testing.T) {
	for _, tc := range []struct {
		err          error
		code         int
		reason, grpc string
	}{
		{core.NewInvalidArgumentError("marker"), 400, "invalid_request", "InvalidArgument"},
		{core.NewUnauthenticatedError("marker"), 401, "unauthenticated", "Unauthenticated"},
		{core.NewPermissionDeniedError("marker"), 403, "permission_denied", "PermissionDenied"},
		{core.NewAlreadyExistsError("marker"), 409, "conflict", "AlreadyExists"},
		{core.NewResourceExhaustedError("marker"), 429, "rate_limited", "ResourceExhausted"},
		{core.NewUnavailableError("marker"), 503, "unavailable", "Unavailable"},
		{errors.New("marker"), 500, "internal", "Internal"},
	} {
		e := credential.PublicError(tc.err)
		if e.StatusCode() != tc.code || e.Error() != tc.reason || credential.GRPCCode(e.StatusCode()).String() != tc.grpc {
			t.Errorf("status %d: %d %s", tc.code, e.StatusCode(), e.Error())
		}
	}
}

type scoped struct{ target credential.Target }

func (s *scoped) CredentialTarget() credential.Target { return s.target }
func TestForwardBoundTarget(t *testing.T) {
	target := credential.Target{Service: "files", Audience: "armory", Environment: "prod"}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer original")
	r.Header.Set("X-User-Id", "injected")
	raw := nhttp.RequestToContext(context.Background(), r)
	if _, err := credential.ForwardHTTP(raw, target); err == nil {
		t.Fatal("unverified")
	}
	ctx, err := credential.Verify(raw, func(context.Context, string) (*scoped, error) { return &scoped{target}, nil })
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer replaced")
	h, err := credential.ForwardHTTP(ctx, target)
	if err != nil || len(h) != 2 || h.Get("Authorization") != "Bearer original" || h.Get("X-Request-Id") == "" {
		t.Fatal("bad allowlist")
	}
	out, err := credential.ForwardGRPC(metadata.AppendToOutgoingContext(ctx, "x-user-id", "injected"), target)
	if err != nil {
		t.Fatal(err)
	}
	md, _ := metadata.FromOutgoingContext(out)
	if len(md) != 2 || md.Get("authorization")[0] != "Bearer original" {
		t.Fatal("outgoing metadata")
	}
	for _, bad := range []credential.Target{{"other", "armory", "prod"}, {"files", "other", "prod"}, {"files", "armory", "test"}, {}} {
		if _, err = credential.ForwardGRPC(ctx, bad); err == nil {
			t.Fatal("accepted wrong target")
		}
	}
	failed, _ := credential.Verify[scoped](ctx, nil)
	if _, err = credential.ForwardHTTP(failed, target); err == nil {
		t.Fatal("previous identity leaked")
	}
}
