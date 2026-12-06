package books

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/webp"
)

// A cover smaller than this looks blurry in Kavita and on e-readers.
const minCoverWidth, minCoverHeight = 400, 600

// coverProblem says what is wrong with a cover image, or "" when it is fine to keep.
func coverProblem(data []byte) string {
	if len(data) == 0 {
		return "missing"
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "unreadable"
	}
	w, h := cfg.Width, cfg.Height
	if w < minCoverWidth || h < minCoverHeight {
		return fmt.Sprintf("only %d×%d", w, h)
	}
	if ratio := float64(w) / float64(h); ratio < 0.45 || ratio > 0.9 {
		return fmt.Sprintf("not cover-shaped at %d×%d", w, h)
	}
	return ""
}

// imageType names an image's media type from its content, not from what a server claimed.
func imageType(data []byte) string {
	_, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return ""
	}
	return "image/" + format
}
