package middleware

import (
	"context"

	"github.com/go-kit/kit/endpoint"
	"github.com/ncraft-io/ncraft/go/pkg/gokit/credential"
	"github.com/opentracing/opentracing-go"
	"github.com/opentracing/opentracing-go/ext"
)

// TraceServer keeps arbitrary error messages and values out of span logs.
func TraceServer(tracer opentracing.Tracer, operation string) endpoint.Middleware {
	return func(next endpoint.Endpoint) endpoint.Endpoint {
		return func(ctx context.Context, request interface{}) (interface{}, error) {
			ctx = credential.WithRequestID(ctx)
			span, ctx := opentracing.StartSpanFromContextWithTracer(ctx, tracer, operation, ext.SpanKindRPCServer)
			defer span.Finish()
			span.SetTag("request_id", credential.RequestID(ctx))
			response, err := next(ctx, request)
			if err != nil {
				ext.Error.Set(span, true)
				span.SetTag("reason", credential.Reason(err))
			}
			return response, err
		}
	}
}
