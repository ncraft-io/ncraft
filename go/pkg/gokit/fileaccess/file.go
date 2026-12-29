// Package fileaccess releases one verified object for one authorized operation.
// The application supplies the current policy decision and the storage reader.
package fileaccess

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"mime"
	"regexp"
	"slices"
	"strings"

	"github.com/mojo-lang/mojo/go/pkg/mojo/core"
)

const (
	Contract = "file.records.v1"
	Preview  = "preview"
	Download = "download"
	// Content must be pinned before sending even a range or a HEAD response.
	// Larger objects need a different immutable streaming adapter.
	MaxBytes int64 = 32 << 20
)

type Target struct {
	RecordID string
	Version  int64
	Purpose  string
}

type Object struct {
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	MediaType string `json:"mediaType"`
}

type Decision struct {
	Contract string
	Target   Target
	Object   Object
	Source   Object
	Region   Region
	// Version of the subject, authority and record bound to this request.
	Revision string
}

var digest = regexp.MustCompile("^[0-9a-f]{64}$")
var recordID = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,95}$")

func (t Target) Valid() bool {
	return recordID.MatchString(t.RecordID) && t.Version > 0 && (t.Purpose == Preview || t.Purpose == Download)
}

func (o Object) Valid() bool {
	typ, params, err := mime.ParseMediaType(o.MediaType)
	return o.Size > 0 && o.Size <= MaxBytes && digest.MatchString(o.SHA256) && err == nil && typ == o.MediaType && len(params) == 0 && strings.Contains(typ, "/")
}

// Supports accepts only the reviewed static operation. Adding a new mandatory
// capability or dynamic schema requires a new adapter.
func Supports(purpose, mapping string, capabilities []string) bool {
	if mapping != "" || (purpose != Preview && purpose != Download) {
		return false
	}
	expected := []string{"rows", "fields", purpose}
	slices.Sort(expected)
	return slices.Equal(expected, capabilities)
}

type Phase uint8

const (
	BeforeOpen Phase = iota
	BeforeDelivery
)

type Resolve func(context.Context, Phase) (Decision, error)
type Open func(context.Context, Object) (io.ReadCloser, error)

// Read rechecks authorization at open and again at delivery. No headers,
// partial bytes or storage metadata escape on error. A caller must provide a
// separate preview object, never the original plus a client-side mask.
func Read(ctx context.Context, d Decision, current Resolve, open Open) ([]byte, error) {
	if current == nil || open == nil || d.Contract != Contract || !d.Target.Valid() || !d.Object.Valid() || d.Revision == "" {
		return nil, core.NewPermissionDeniedError("invalid file restrictions")
	}
	verify := func(phase Phase) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		latest, err := current(ctx, phase)
		if err != nil {
			return err
		}
		if latest != d {
			return core.NewAlreadyExistsError("file authorization changed")
		}
		return nil
	}
	if err := verify(BeforeOpen); err != nil {
		return nil, err
	}
	source := d.Object
	dynamic := d.Region != (Region{}) || d.Source != (Object{})
	if dynamic {
		if !d.Region.Valid() || d.Target.Purpose != Preview || !d.Source.Valid() || d.Source.SHA256 == d.Object.SHA256 || d.Object.MediaType != "image/png" {
			return nil, core.NewPermissionDeniedError("invalid preview decision")
		}
		source = d.Source
	}
	r, err := open(ctx, source)
	if err != nil || r == nil {
		return nil, core.NewUnavailableError("file unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(r, source.Size+1))
	closed := r.Close()
	if err != nil || closed != nil || int64(len(data)) != source.Size || fmt.Sprintf("%x", sha256.Sum256(data)) != source.SHA256 {
		return nil, core.NewUnavailableError("file unavailable")
	}
	if dynamic {
		data, err = RenderPreview(data, source.MediaType, d.Region)
		if err != nil || int64(len(data)) != d.Object.Size || fmt.Sprintf("%x", sha256.Sum256(data)) != d.Object.SHA256 {
			return nil, core.NewUnavailableError("file unavailable")
		}
	}
	if err := verify(BeforeDelivery); err != nil {
		return nil, err
	}
	return data, nil
}
