package fileaccess

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"testing"
)

func TestPinnedCrop(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	img.Set(1, 0, color.Black)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	data := append(buf.Bytes(), []byte("private-marker")...)
	region := Region{1, 0, 1, 1}
	preview, err := RenderPreview(data, "image/png", region)
	if err != nil || bytes.Contains(preview, []byte("private-marker")) {
		t.Fatal(err)
	}
	obj := func(b []byte) Object {
		return Object{SHA256: fmt.Sprintf("%x", sha256.Sum256(b)), Size: int64(len(b)), MediaType: "image/png"}
	}
	d := Decision{Contract: Contract, Target: Target{"x", 1, Preview}, Revision: "one", Source: obj(data), Object: obj(preview), Region: region}
	read := func() ([]byte, error) {
		return Read(t.Context(), d, func(context.Context, Phase) (Decision, error) { return d, nil }, func(_ context.Context, o Object) (io.ReadCloser, error) {
			if o != obj(data) {
				t.Fatal("source changed")
			}
			return io.NopCloser(bytes.NewReader(data)), nil
		})
	}
	got, err := read()
	if err != nil || !bytes.Equal(got, preview) {
		t.Fatal(err)
	}
	d.Region.X = 0
	if b, e := read(); e == nil || b != nil {
		t.Fatal("changed crop delivered")
	}
	d.Region = region
	d.Target.Purpose = Download
	if b, e := read(); e == nil || b != nil {
		t.Fatal("wrong purpose")
	}
	for _, bad := range []Region{{-1, 0, 1, 1}, {0, 0, 3, 2}, {0, 0, 4, 1}, {0, 0, 0, 0}} {
		if _, e := RenderPreview(data, "image/png", bad); e == nil {
			t.Fatal(bad)
		}
	}
}
