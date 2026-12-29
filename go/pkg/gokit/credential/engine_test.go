package credential_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/go-kit/kit/endpoint"
	"github.com/mojo-lang/mojo/go/pkg/mojo/core"
	"github.com/ncraft-io/ncraft/go/pkg/gokit/credential"
	nhttp "github.com/ncraft-io/ncraft/go/pkg/gokit/transport/http"
	"google.golang.org/grpc/metadata"
)

type provider struct{ config *credential.Enforcement }

func (p provider) IAM(map[string]interface{}) (*credential.Enforcement, error) { return p.config, nil }

func TestBindAndEnforce(t *testing.T) {
	methods := []credential.Method{
		{Name: "read", RPC: "/test.Service/read", Access: "resource", Credential: "session", Requirement: "items/read"},
		{Name: "start", RPC: "/test.Service/start", Access: "public", Credential: "none", Requirement: "login"},
		{Name: "verify", RPC: "/test.Service/verify", Access: "flow", Credential: "challenge", Requirement: "verify"},
	}
	var trail string
	denied := errors.New("denied")
	config := &credential.Enforcement{
		Transport: func(next endpoint.Endpoint) endpoint.Endpoint { return next },
		Check: func(m credential.Method) error {
			if m.Requirement == "items/not_bound" {
				return denied
			}
			return nil
		},
		Verify: func(ctx context.Context, m credential.Method, req any) (context.Context, error) {
			trail += "verify "
			if m.Credential == "challenge" {
				if req != "flow" {
					return ctx, denied
				}
				return ctx, nil
			}
			return credential.Verify(ctx, func(context.Context, string) (*subject, error) { return &subject{"alice"}, nil })
		},
		Authorize: func(ctx context.Context, m credential.Method, req any) error {
			trail += "authorize "
			if m.Access == "resource" {
				p, ok := credential.Verified[subject](ctx)
				if !ok || p.id != "alice" || req != "owned" {
					return denied
				}
			}
			return nil
		},
		Observe: func(ctx context.Context, _ credential.Method, _ any, failure error) error {
			if credential.RequestID(ctx) == "" {
				t.Fatal("missing request ID")
			}
			if failure != nil {
				trail += "deny"
			} else {
				trail += "allow"
			}
			return nil
		},
	}
	bind := func(methods []credential.Method, p any) (*credential.Engine, error) {
		return credential.Bind("test.Service", methods, p, nil)
	}
	for _, p := range []any{nil, provider{}, provider{&credential.Enforcement{}}} {
		if _, err := bind(methods, p); err == nil {
			t.Fatal("missing dependency")
		}
	}
	for _, invalid := range []credential.Method{methods[0], {Name: "other", RPC: "/test.Service/other", Access: "unmapped", Requirement: "unknown"}, {Name: "other", RPC: "/test.Service/other", Access: "self", Credential: "none", Requirement: "self"}, {Name: "other", RPC: "/test.Service/other", Access: "resource", Credential: "session", Requirement: "items/not_bound"}} {
		if _, err := bind(append(methods, invalid), provider{config}); err == nil {
			t.Fatal("invalid method accepted")
		}
	}
	engine, err := bind(methods, provider{config})
	if err != nil {
		t.Fatal(err)
	}
	next := func(context.Context, any) (any, error) { trail += "run "; return true, nil }
	ctx := context.Background()
	if _, err := (*credential.Engine)(nil).Wrap("start", next)(ctx, nil); !core.IsUnavailableError(err) {
		t.Fatal("unbound endpoint exposed")
	}
	r := httptest.NewRequest("GET", "/items", nil)
	r.Header.Set("Authorization", "Bearer test")
	for _, signed := range []context.Context{nhttp.RequestToContext(ctx, r), metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer test"))} {
		for _, tc := range []struct {
			ctx               context.Context
			name, input, want string
			ok                bool
		}{
			{signed, "read", "owned", "verify authorize run allow", true}, {signed, "read", "foreign", "verify authorize deny", false},
			{ctx, "read", "", "verify deny", false}, {ctx, "start", "", "authorize run allow", true}, {signed, "start", "", "deny", false},
			{ctx, "verify", "flow", "verify authorize run allow", true}, {signed, "verify", "flow", "deny", false}, {ctx, "verify", "", "verify deny", false},
			{signed, "unknown", "", "", false},
		} {
			trail = ""
			value, err := engine.Wrap(tc.name, next)(tc.ctx, tc.input)
			if trail != tc.want || tc.ok != (err == nil) || tc.ok != (value != nil) {
				t.Fatalf("%s: %q, %v", tc.name, trail, err)
			}
		}
	}
}

func TestStepUpAndCredentialSeparation(t *testing.T) {
	ctx := context.Background()
	signed := metadata.NewIncomingContext(ctx, metadata.Pairs("x-armory-step-up", "fresh"))
	value, err := credential.OperationProof(signed)
	if value != "fresh" || err != nil {
		t.Fatal("valid proof rejected")
	}
	if _, err = credential.OperationProof(ctx); credential.Reason(err) != "step_up_required" || credential.PublicError(err).StatusCode() != 428 {
		t.Fatal(err)
	}
	for _, x := range []context.Context{metadata.NewIncomingContext(ctx, metadata.Pairs("x-armory-step-up", "one", "x-armory-step-up", "two")), nhttp.RequestToContext(ctx, httptest.NewRequest("GET", "/items?proof=hidden", nil))} {
		if _, err := credential.OperationProof(x); err == nil || credential.Reason(err) != "unauthenticated" {
			t.Fatal("invalid proof accepted")
		}
	}
	methods := []credential.Method{{Name: "probe", RPC: "/demo/probe", Access: "self", Credential: "pat", Requirement: "auth.probe"}}
	cfg := &credential.Enforcement{
		Check:     func(credential.Method) error { return nil },
		Transport: func(e endpoint.Endpoint) endpoint.Endpoint { return e },
		Verify: func(ctx context.Context, _ credential.Method, _ any) (context.Context, error) {
			t.Fatal("PAT reached session verifier")
			return ctx, nil
		},
		Authorize: func(context.Context, credential.Method, any) error { return nil },
		Observe:   func(context.Context, credential.Method, any, error) error { return nil },
	}
	if _, err := credential.Bind("demo", methods, provider{cfg}, nil); err == nil {
		t.Fatal("missing PAT verifier accepted")
	}
	called := false
	cfg.VerifyPAT = func(ctx context.Context, _ credential.Method, _ any) (context.Context, error) {
		called = true
		return ctx, nil
	}
	e, err := credential.Bind("demo", methods, provider{cfg}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Wrap("probe", func(context.Context, any) (any, error) { return true, nil })(signed, nil)
	if err != nil || !called {
		t.Fatal("wrong verifier")
	}
}

func TestDelegatedTaskIsolation(t *testing.T) {
	called := false
	cfg := &credential.Enforcement{
		Transport: func(e endpoint.Endpoint) endpoint.Endpoint { return e },
		Verify: func(ctx context.Context, _ credential.Method, _ any) (context.Context, error) {
			t.Fatal("session fallback")
			return ctx, nil
		},
		Check: func(credential.Method) error { return nil }, Authorize: func(context.Context, credential.Method, any) error { return nil },
		Observe: func(context.Context, credential.Method, any, error) error { return nil },
	}
	method := credential.Method{Name: "claim", RPC: "/test.Work/claim", Access: "delegated", Credential: "task", Requirement: "job.claim"}
	bind := func() (*credential.Engine, error) {
		return credential.Bind("test.Work", []credential.Method{method}, provider{cfg}, nil)
	}
	if _, err := bind(); err == nil {
		t.Fatal("missing task verifier")
	}
	cfg.VerifyTask = func(ctx context.Context, _ credential.Method, _ any) (context.Context, error) {
		called = true
		return ctx, nil
	}
	engine, err := bind()
	if err != nil {
		t.Fatal(err)
	}
	_, err = engine.Wrap("claim", func(context.Context, any) (any, error) { return nil, nil })(context.Background(), nil)
	if err != nil || !called {
		t.Fatal("task verifier not reached")
	}
	method.Access = "self"
	if _, err := bind(); err == nil {
		t.Fatal("task admitted on self endpoint")
	}
}
