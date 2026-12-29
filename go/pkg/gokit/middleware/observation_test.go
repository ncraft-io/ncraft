package middleware

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/go-kit/kit/log"
	"github.com/ncraft-io/ncraft/go/pkg/gokit/credential"
	"github.com/opentracing/opentracing-go/mocktracer"
)

func TestObservabilityDoesNotRecordCredentials(t *testing.T) {
	tracer := mocktracer.New()
	var output bytes.Buffer
	ctx := credential.WithRequestID(context.WithValue(context.Background(), "access_key", "private-marker"))
	fail := func(context.Context, interface{}) (interface{}, error) { return nil, errors.New("private-marker") }
	_, err := Logging(log.NewLogfmtLogger(&output))(TraceServer(tracer, "test")(fail))(ctx, "private-marker")
	if err == nil || len(tracer.FinishedSpans()) != 1 || getAccessKey(ctx) != "" {
		t.Fatal("missing failure or unsafe metric")
	}
	span := tracer.FinishedSpans()[0]
	text := fmt.Sprint(output.String(), span.Tags(), span.Logs())
	if strings.Contains(text, "private-marker") || !strings.Contains(text, credential.RequestID(ctx)) || !strings.Contains(text, "internal") {
		t.Fatal("unsafe observation")
	}
}
