package credential_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/ncraft-io/ncraft/go/pkg/gokit/credential"
	nhttp "github.com/ncraft-io/ncraft/go/pkg/gokit/transport/http"
	"google.golang.org/grpc/metadata"
)

func TestRequireService(t *testing.T) {
	key := rand.Text() + rand.Text()
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	ctx := context.Background()
	req := httptest.NewRequest("POST", "/verify", nil)
	req.Header.Set("X-NCraft-Service", key)
	httpCtx := nhttp.RequestToContext(ctx, req)
	md := metadata.Pairs("x-ncraft-service", key)
	for _, valid := range []context.Context{httpCtx, metadata.NewIncomingContext(ctx, md)} {
		if credential.RequireService(valid, digest) != nil || credential.RequireService(valid, "") == nil || credential.RequireService(valid, fmt.Sprintf("%x", sha256.Sum256([]byte("other")))) == nil {
			t.Fatal("service verifier mismatch")
		}
	}
	mixed := metadata.NewIncomingContext(httpCtx, md)
	if credential.RequireService(mixed, digest) == nil {
		t.Fatal("ambiguous transport")
	}
	req.Header["x-ncraft-service"] = []string{key}
	for _, bad := range []context.Context{ctx, httpCtx, metadata.NewIncomingContext(ctx, metadata.Pairs("x-ncraft-service", key, "x-ncraft-service", key))} {
		if credential.RequireService(bad, digest) == nil {
			t.Fatal("accepted missing or duplicate service proof")
		}
	}
}
