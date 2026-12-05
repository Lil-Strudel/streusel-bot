package books

import (
	"encoding/base64"
	"testing"
)

func TestPublicCover(t *testing.T) {
	orig := "https://assets.hardcover.app/edition/30413180/d1f1b7a8.jpeg?w=300&h=450"
	for in, want := range map[string]string{
		orig: orig,
		"/api/covers/c1?url=" + base64.URLEncoding.EncodeToString([]byte(orig)):           orig,
		"/shelf/api/covers/c1?url=" + base64.RawURLEncoding.EncodeToString([]byte(orig)):  orig,
		"/api/covers/c1?url=" + base64.URLEncoding.EncodeToString([]byte("javascript:x")): "",
		"/api/covers/c1":          "",
		"/static/cover.jpg":       "",
		"":                        "",
		"ftp://example.com/x.jpg": "",
	} {
		if got := PublicCover(in); got != want {
			t.Errorf("PublicCover(%q) = %q, want %q", in, got, want)
		}
	}
}
