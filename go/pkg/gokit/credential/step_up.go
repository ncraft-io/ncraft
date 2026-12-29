package credential

import (
	"context"
	"net/url"
	"strings"

	"github.com/mojo-lang/mojo/go/pkg/mojo/core"
	nhttp "github.com/ncraft-io/ncraft/go/pkg/gokit/transport/http"
	"google.golang.org/grpc/metadata"
)

// StepUpRequired signals that the signed-in user needs to prove this operation.
// The challenge and its proof are exchanged separately, never in the URL.
func StepUpRequired() error {
	return core.NewError(&core.ErrorCode{Code: 428, Name: "STEP_UP_REQUIRED", HttpStatusCode: 428}, "step_up_required")
}

// OperationProof accepts a single opaque header for existing operations with
// no request body. The consuming service must bind and consume it atomically.
func OperationProof(ctx context.Context) (string, error) {
	request, httpOK := nhttp.RequestFromContext(ctx)
	md, rpcOK := metadata.FromIncomingContext(ctx)
	if httpOK && rpcOK {
		return "", invalid()
	}
	var h map[string][]string
	if httpOK {
		q, err := url.ParseQuery(request.URL.RawQuery)
		if err != nil {
			return "", invalid()
		}
		for k := range q {
			if isProofKey(k) {
				return "", invalid()
			}
		}
		h = request.Header
	} else if rpcOK {
		h = md
	}
	var values []string
	for k, v := range h {
		if strings.EqualFold(k, "x-armory-step-up") {
			values = append(values, v...)
		} else if isProofKey(k) {
			return "", invalid()
		}
	}
	if len(values) == 0 {
		return "", StepUpRequired()
	}
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 256 || strings.ContainsAny(values[0], " ,\t\n\r") {
		return "", invalid()
	}
	return values[0], nil
}

func isProofKey(k string) bool {
	switch compactKey.Replace(strings.ToLower(k)) {
	case "xarmorystepup", "stepupproof", "proof":
		return true
	}
	return false
}
