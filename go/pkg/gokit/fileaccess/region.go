package fileaccess

import (
	"bytes"
	"errors"
	"image"
	"image/draw"
	_ "image/jpeg"
	"image/png"
)

// Region is set only by the publishing authority. Re-encode a bounded,
// strictly partial crop so metadata, hidden RGB and trailing bytes never pass.
type Region struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

func (r Region) Valid() bool {
	return r.X >= 0 && r.Y >= 0 && r.X <= 16384 && r.Y <= 16384 && r.Width > 0 && r.Height > 0 && r.Width <= 2048 && r.Height <= 2048
}

func RenderPreview(data []byte, typ string, r Region) ([]byte, error) {
	invalid := errors.New("invalid preview region or image")
	if !r.Valid() || int64(len(data)) > MaxBytes {
		return nil, invalid
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "png" && format != "jpeg") || typ != "image/"+format || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 16384 || cfg.Height > 16384 || cfg.Width*cfg.Height > 16000000 || r.X+r.Width > cfg.Width || r.Y+r.Height > cfg.Height || r.Width*r.Height >= cfg.Width*cfg.Height {
		return nil, invalid
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil || src.Bounds() != image.Rect(0, 0, cfg.Width, cfg.Height) {
		return nil, invalid
	}
	dst := image.NewRGBA(image.Rect(0, 0, r.Width, r.Height))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), src, image.Pt(r.X, r.Y), draw.Over)
	var out bytes.Buffer
	if err := png.Encode(&out, dst); err != nil {
		return nil, invalid
	}
	return out.Bytes(), nil
}
