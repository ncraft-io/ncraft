package middleware

import (
	"context"
	"time"

	"github.com/go-kit/kit/endpoint"
	"github.com/go-kit/kit/log"
	"github.com/ncraft-io/ncraft/go/pkg/gokit/credential"
)

// Logging returns an endpoint middleware that logs the
// duration of each invocation, and the resulting error, if any.
func Logging(logger log.Logger) endpoint.Middleware {
	return func(next endpoint.Endpoint) endpoint.Endpoint {
		return func(ctx context.Context, request interface{}) (response interface{}, err error) {
			ctx = credential.WithRequestID(ctx)
			defer func(begin time.Time) {
				logger.Log("error", credential.Reason(err), "request_id", credential.RequestID(ctx), "took", time.Since(begin))
			}(time.Now())
			return next(ctx, request)
		}
	}
}
