package credential

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"strings"

	"github.com/mojo-lang/mojo/go/pkg/mojo/core"
	nhttp "github.com/ncraft-io/ncraft/go/pkg/gokit/transport/http"
	"google.golang.org/grpc/metadata"
)

// RequireService authenticates the calling deployment separately from the
// bearer subject. The host supplies its pinned verifier, never a caller ID.
func RequireService(ctx context.Context, digest string) error {
	request, httpOK := nhttp.RequestFromContext(ctx)
	md, rpcOK := metadata.FromIncomingContext(ctx)
	denied := core.NewPermissionDeniedError("service authentication required")
	if httpOK == rpcOK {
		return denied
	}
	var headers map[string][]string
	if httpOK {
		headers = request.Header
	} else {
		headers = md
	}
	var values []string
	for k, v := range headers {
		if strings.EqualFold(k, "X-NCraft-Service") {
			values = append(values, v...)
		}
	}
	want, err := hex.DecodeString(digest)
	if err != nil || len(want) != sha256.Size || len(values) != 1 || len(values[0]) < 32 || len(values[0]) > 256 || strings.ContainsAny(values[0], " ,\t\r\n") {
		return denied
	}
	got := sha256.Sum256([]byte(values[0]))
	if subtle.ConstantTimeCompare(got[:], want) != 1 {
		return denied
	}
	return nil
}
