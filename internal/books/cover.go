package books

import (
	"encoding/base64"
	"net/url"
	"strings"
)

// PublicCover turns Shelfmark's cover_url into a URL Discord can fetch, or "". With cover
// caching on, Shelfmark answers with its own relative proxy path,
// /api/covers/<id>?url=<base64url of the original>, which only works behind its login.
func PublicCover(raw string) string {
	if absoluteHTTP(raw) {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.Contains(u.Path, "/api/covers/") {
		return ""
	}
	enc := u.Query().Get("url")
	for _, e := range []*base64.Encoding{base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := e.DecodeString(enc); err == nil && absoluteHTTP(string(b)) {
			return string(b)
		}
	}
	return ""
}

func absoluteHTTP(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}
