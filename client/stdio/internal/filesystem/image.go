package filesystem

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"

	minsherrors "minsh/client/stdio/internal/errors"
	"minsh/client/stdio/internal/models"
)

// The base64 form of a 160 KiB image fits inside a 256 KiB Mux bundle.
const maxImageBytes = 160 * 1024
const maxImagePixels = 16_000_000

var imageSlots = make(chan struct{}, 2)
var errImageSize = minsherrors.InvalidInputf("image exceeds the 160 KiB response limit; request a smaller max_side (try 192)")

type imageBuffer struct{ buffer bytes.Buffer }

func (b *imageBuffer) Write(p []byte) (int, error) {
	if len(p) > maxImageBytes-b.buffer.Len() {
		return 0, errImageSize
	}
	return b.buffer.Write(p)
}

// ReadImage decodes only PNG and JPEG, from the same pinned root as text reads.
func (s *Service) ReadImage(ctx context.Context, path, format string, maxSide int) (*models.ImageResult, error) {
	if maxSide < 0 || (format != "original" && format != "png") {
		return nil, minsherrors.InvalidInputf("expected format original or png and a non-negative max_side")
	}
	select {
	case imageSlots <- struct{}{}:
		defer func() { <-imageSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	data, _, err := s.readRegular(ctx, path, s.limits.MaxFileBytes)
	if errors.Is(err, errReadLimit) || errors.Is(err, errNotRegular) {
		return nil, minsherrors.InvalidInputf("image must be a regular file within max_file_bytes")
	}
	if err != nil {
		return nil, err
	}
	config, kind, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (kind != "png" && kind != "jpeg") {
		return nil, minsherrors.InvalidInputf("expected a valid PNG or JPEG; other source formats require external conversion")
	}
	w, h := config.Width, config.Height
	if w <= 0 || h <= 0 || w > maxImagePixels/h {
		return nil, minsherrors.InvalidInputf("image exceeds the 16 megapixel decode limit")
	}
	resize := maxSide > 0 && maxSide < max(w, h)
	if !resize && format == "original" && len(data) > maxImageBytes {
		return nil, errImageSize
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, minsherrors.InvalidInputf("invalid image data")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if resize {
		longest := max(w, h)
		// int64 also supports panoramas on 32-bit hosts.
		width := max(1, int(int64(w)*int64(maxSide)/int64(longest)))
		height := max(1, int(int64(h)*int64(maxSide)/int64(longest)))
		dst := image.NewNRGBA(image.Rect(0, 0, width, height))
		for y := 0; y < height; y++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			for x := 0; x < width; x++ {
				dst.Set(x, y, src.At(int(int64(x)*int64(w)/int64(width)), int(int64(y)*int64(h)/int64(height))))
			}
		}
		src, w, h = dst, width, height
	}
	if resize || format == "png" {
		var out imageBuffer
		if format == "png" || kind == "png" {
			kind = "png"
			err = png.Encode(&out, src)
		} else {
			err = jpeg.Encode(&out, src, nil)
		}
		if err != nil {
			return nil, err
		}
		data = out.buffer.Bytes()
	}
	return &models.ImageResult{Data: data, MIMEType: "image/" + kind, Width: w, Height: h}, nil
}
