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
	w, h, ok := coverSize(data)
	if !ok {
		return "unreadable"
	}
	if w < minCoverWidth || h < minCoverHeight {
		return fmt.Sprintf("only %d×%d", w, h)
	}
	if !coverShaped(w, h) {
		return fmt.Sprintf("not cover-shaped at %d×%d", w, h)
	}
	return ""
}

func coverSize(data []byte) (w, h int, ok bool) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

func coverShaped(w, h int) bool {
	ratio := float64(w) / float64(h)
	return ratio >= 0.45 && ratio <= 0.9
}

// betterCover reports whether replacement should take cur's place. Any readable picture
// beats none; otherwise it must be good, or at least half as tall again and cover-shaped,
// since Shelfmark's cover cache rarely serves more than 500 pixels.
func betterCover(cur, replacement []byte) bool {
	rw, rh, ok := coverSize(replacement)
	if !ok {
		return false
	}
	if coverProblem(replacement) == "" {
		return true
	}
	_, ch, readable := coverSize(cur)
	if !readable {
		return true
	}
	return coverShaped(rw, rh) && float64(rh) >= 1.5*float64(ch)
}

// imageType names an image's media type from its content, not from what a server claimed.
func imageType(data []byte) string {
	_, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return ""
	}
	return "image/" + format
}
