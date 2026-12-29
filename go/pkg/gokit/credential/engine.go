package credential

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-kit/kit/endpoint"
	"github.com/mojo-lang/mojo/go/pkg/mojo/core"
)

// Method is compiled from IDL. Transport headers cannot override a rule.
type Method struct {
	Name, RPC, Access, Credential, Requirement string
	HTTP                                       []string
}

type Provider interface {
	IAM(options map[string]interface{}) (*Enforcement, error)
}

// Enforcement supplies application-specific verification, authorization and
// observation. Check resolves all named requirements before listeners start.
type Enforcement struct {
	Check      func(Method) error
	VerifyTask func(context.Context, Method, any) (context.Context, error)
	VerifyPAT  func(context.Context, Method, any) (context.Context, error)
	Verify     func(context.Context, Method, any) (context.Context, error)
	Authorize  func(context.Context, Method, any) error
	Observe    func(context.Context, Method, any, error) error
	Transport  endpoint.Middleware
}

type Engine struct {
	policy  Enforcement
	methods map[string]Method
}

func Bind(service string, methods []Method, provider any, options map[string]interface{}) (*Engine, error) {
	p, ok := provider.(Provider)
	if !ok || service == "" || len(methods) == 0 {
		return nil, fmt.Errorf("IAM provider or manifest missing")
	}
	cfg, err := p.IAM(options)
	if err != nil {
		return nil, err
	}
	if cfg == nil || cfg.Check == nil || cfg.Verify == nil || cfg.Authorize == nil || cfg.Observe == nil || cfg.Transport == nil {
		return nil, fmt.Errorf("IAM dependencies incomplete")
	}
	e := &Engine{policy: *cfg, methods: map[string]Method{}}
	for _, m := range methods {
		if m.Name == "" || m.RPC != "/"+service+"/"+m.Name || m.Requirement == "" || e.methods[m.Name].Name != "" {
			return nil, fmt.Errorf("invalid IAM descriptor for %s", m.Name)
		}
		valid := false
		switch m.Access {
		case "public":
			valid = m.Credential == "none"
		case "flow":
			valid = m.Credential == "activation" || m.Credential == "challenge"
		case "self":
			valid = m.Credential == "session" || m.Credential == "pat" && cfg.VerifyPAT != nil
		case "delegated":
			valid = m.Credential == "session" || m.Credential == "task" && cfg.VerifyTask != nil
		case "admin", "resolver":
			valid = m.Credential == "session"
		case "resource":
			resource, action, ok := strings.Cut(m.Requirement, "/")
			valid = ok && resource != "" && action != "" && m.Credential == "session"
		}
		if !valid {
			return nil, fmt.Errorf("unsupported rule for %s", m.RPC)
		}
		if err := cfg.Check(m); err != nil {
			return nil, err
		}
		e.methods[m.Name] = m
	}
	return e, nil
}

// Wrap runs once around the shared endpoint, outside transport-independent
// business middlewares. A failed binding never exposes a raw endpoint.
func (e *Engine) Wrap(name string, next endpoint.Endpoint) endpoint.Endpoint {
	if e == nil || next == nil {
		return func(context.Context, any) (any, error) { return nil, unavailable() }
	}
	m, found := e.methods[name]
	return e.policy.Transport(func(ctx context.Context, req any) (any, error) {
		ctx = WithRequestID(ctx)
		if !found {
			return nil, core.NewPermissionDeniedError("unregistered method")
		}
		var err error
		if m.Credential == "none" || m.Credential == "challenge" {
			err = Anonymous(ctx)
		}
		if err == nil && m.Credential != "none" {
			verify := e.policy.Verify
			if m.Credential == "pat" {
				verify = e.policy.VerifyPAT
			} else if m.Credential == "task" {
				verify = e.policy.VerifyTask
			}
			verified, failure := verify(ctx, m, req)
			err = failure
			if err == nil {
				if verified == nil {
					return nil, unavailable()
				}
				ctx = verified
			}
		}
		if err == nil {
			err = e.policy.Authorize(ctx, m, req)
		}
		var result any
		if err == nil {
			result, err = next(ctx, req)
		}
		if observeErr := e.policy.Observe(ctx, m, result, err); observeErr != nil {
			return nil, unavailable()
		}
		if err != nil {
			return nil, err
		}
		return result, nil
	})
}
