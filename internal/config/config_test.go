package config

import (
	"strings"
	"testing"
)

func base(t *testing.T) {
	for k, v := range map[string]string{
		"DISCORD_TOKEN": "t", "DISCORD_GUILD_ID": "1", "DISCORD_ADMIN_ID": "2", "DISCORD_REQUESTS_CHANNEL_ID": "3",
		"ACTION_HMAC_KEY": strings.Repeat("k", 32), "ANTHROPIC_API_KEY": "a",
	} {
		t.Setenv(k, v)
	}
}

func TestFakeBackendsNeedOnlyDiscord(t *testing.T) {
	base(t)
	t.Setenv("BACKENDS", "fake")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Apps.ShelfmarkURL != "http://shelfmark:8084" || c.LLM.Model != "claude-opus-5-5" || c.LLM.Price.Output != 20 {
		t.Errorf("defaults = %+v", c)
	}
}

func TestRealBackendsListEveryMissingSecret(t *testing.T) {
	base(t)
	_, err := Load()
	if err == nil {
		t.Fatal("want error")
	}
	for _, k := range []string{"DATABASE_URL", "SHELFMARK_API_KEY", "SEERR_PASSWORD", "QBITTORRENT_PASSWORD", "WEBHOOK_SECRET_JELLYFIN"} {
		if !strings.Contains(err.Error(), k) {
			t.Errorf("error does not name %s: %v", k, err)
		}
	}
}

func TestShortActionKeyRejected(t *testing.T) {
	base(t)
	t.Setenv("BACKENDS", "fake")
	t.Setenv("ACTION_HMAC_KEY", "short")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "32") {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenAIProviderNeedsBaseURL(t *testing.T) {
	base(t)
	t.Setenv("BACKENDS", "fake")
	t.Setenv("LLM_PROVIDER", "openai")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "LLM_BASE_URL") {
		t.Fatalf("err = %v", err)
	}
}

func TestPublicTorrentIndexers(t *testing.T) {
	base(t)
	t.Setenv("BACKENDS", "fake")
	t.Setenv("PUBLIC_TORRENT_INDEXERS", " 1337x, The Pirate Bay ,,")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.PublicTorrentIndexers, "|") != "1337x|the pirate bay" {
		t.Errorf("public torrent indexers = %q", c.PublicTorrentIndexers)
	}
}
