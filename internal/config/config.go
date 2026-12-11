// Package config reads Streusel's settings from the environment and checks them once, at
// start, so a missing secret fails the rollout instead of the first request.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	LogLevel    string
	HTTPAddr    string
	MetricsAddr string
	DatabaseURL string
	// Backends is "real" or "fake"; fake serves a small built-in catalogue for development.
	Backends string

	Discord struct {
		Token, GuildID, AdminID, RequestsChannelID, HouseholdRoleID, FriendRoleID string
	}

	LLM struct {
		Provider      string
		Model         string
		APIKey        string
		BaseURL       string
		Effort        string
		TextToolCalls bool
		Fallbacks     bool
		Price         struct{ Input, Output, CacheRead, CacheWrite float64 }
	}

	Agent struct {
		MaxSteps int
		Timeout  time.Duration
	}

	Apps struct {
		ShelfmarkURL, SeerrURL, SonarrURL, RadarrURL, QBittorrentURL, SABnzbdURL, KavitaURL, JellyfinURL string
	}

	Creds struct {
		Shelfmark, Sonarr, Radarr, SABnzbd, Kavita, Jellyfin string
		SeerrEmail, SeerrPassword                            string
		QBittorrentUser, QBittorrentPassword                 string
	}

	Webhooks struct{ Sonarr, Radarr, Seerr, Jellyfin string }

	ActionKey         string
	LibraryRoot       string
	KavitaBookLibrary int
	// PublicTorrentIndexers are the Prowlarr indexers, lowercased, whose torrents anyone may
	// download. Torrents from every other indexer are treated as a private tracker's.
	PublicTorrentIndexers []string
}

type reader struct {
	missing []string
	bad     []string
}

func (r *reader) str(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func (r *reader) req(key string) string {
	v := os.Getenv(key)
	if v == "" {
		r.missing = append(r.missing, key)
	}
	return v
}

func (r *reader) num(key string, def float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		r.bad = append(r.bad, key)
	}
	return f
}

func (r *reader) boolean(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		r.bad = append(r.bad, key)
	}
	return b
}

// Load reads the environment. With BACKENDS=fake only the Discord settings are required.
func Load() (Config, error) {
	var r reader
	var c Config
	c.LogLevel = r.str("LOG_LEVEL", "info")
	c.HTTPAddr = r.str("HTTP_ADDR", ":8080")
	c.MetricsAddr = r.str("METRICS_ADDR", ":9090")
	c.Backends = r.str("BACKENDS", "real")
	real := c.Backends == "real"
	if c.Backends != "real" && c.Backends != "fake" {
		r.bad = append(r.bad, "BACKENDS")
	}

	c.Discord.Token = r.req("DISCORD_TOKEN")
	c.Discord.GuildID = r.req("DISCORD_GUILD_ID")
	c.Discord.AdminID = r.req("DISCORD_ADMIN_ID")
	c.Discord.RequestsChannelID = r.req("DISCORD_REQUESTS_CHANNEL_ID")
	c.Discord.HouseholdRoleID = r.str("DISCORD_HOUSEHOLD_ROLE_ID", "")
	c.Discord.FriendRoleID = r.str("DISCORD_FRIEND_ROLE_ID", "")

	c.LLM.Provider = r.str("LLM_PROVIDER", "anthropic")
	c.LLM.Model = r.str("LLM_MODEL", "claude-opus-5-5")
	c.LLM.BaseURL = r.str("LLM_BASE_URL", "")
	c.LLM.Effort = r.str("LLM_EFFORT", "low")
	c.LLM.TextToolCalls = r.boolean("LLM_TEXT_TOOL_CALLS", false)
	c.Agent.MaxSteps = int(r.num("AGENT_MAX_STEPS", 20))
	c.Agent.Timeout = time.Duration(r.num("AGENT_TIMEOUT_SECONDS", 300) * float64(time.Second))
	c.LLM.Fallbacks = r.boolean("LLM_FALLBACKS", true)
	switch c.LLM.Provider {
	case "anthropic":
		c.LLM.APIKey = r.req("ANTHROPIC_API_KEY")
		c.LLM.Price.Input = r.num("LLM_PRICE_INPUT", 4)
		c.LLM.Price.Output = r.num("LLM_PRICE_OUTPUT", 20)
		c.LLM.Price.CacheRead = r.num("LLM_PRICE_CACHE_READ", 0.2)
		c.LLM.Price.CacheWrite = r.num("LLM_PRICE_CACHE_WRITE", 5)
	case "openai":
		if c.LLM.BaseURL == "" {
			r.missing = append(r.missing, "LLM_BASE_URL")
		}
		c.LLM.APIKey = r.str("LLM_API_KEY", "")
		c.LLM.Price.Input = r.num("LLM_PRICE_INPUT", 0)
		c.LLM.Price.Output = r.num("LLM_PRICE_OUTPUT", 0)
		c.LLM.Price.CacheRead = r.num("LLM_PRICE_CACHE_READ", 0)
		c.LLM.Price.CacheWrite = r.num("LLM_PRICE_CACHE_WRITE", 0)
	case "fake":
	default:
		r.bad = append(r.bad, "LLM_PROVIDER")
	}

	c.Apps.ShelfmarkURL = r.str("SHELFMARK_URL", "http://shelfmark:8084")
	c.Apps.SeerrURL = r.str("SEERR_URL", "http://seerr:5055")
	c.Apps.SonarrURL = r.str("SONARR_URL", "http://sonarr:8989")
	c.Apps.RadarrURL = r.str("RADARR_URL", "http://radarr:7878")
	c.Apps.QBittorrentURL = r.str("QBITTORRENT_URL", "http://qbittorrent:8080")
	c.Apps.SABnzbdURL = r.str("SABNZBD_URL", "http://sabnzbd:8080")
	c.Apps.KavitaURL = r.str("KAVITA_URL", "http://kavita:5000")
	c.Apps.JellyfinURL = r.str("JELLYFIN_URL", "http://jellyfin:8096")

	need := r.str
	if real {
		need = func(k, _ string) string { return r.req(k) }
		c.DatabaseURL = r.req("DATABASE_URL")
	} else {
		c.DatabaseURL = r.str("DATABASE_URL", "")
	}
	c.Creds.Shelfmark = need("SHELFMARK_API_KEY", "")
	c.Creds.Sonarr = need("SONARR_API_KEY", "")
	c.Creds.Radarr = need("RADARR_API_KEY", "")
	c.Creds.SABnzbd = need("SABNZBD_API_KEY", "")
	c.Creds.Kavita = need("KAVITA_API_KEY", "")
	c.Creds.Jellyfin = need("JELLYFIN_API_KEY", "")
	c.Creds.SeerrEmail = need("SEERR_EMAIL", "")
	c.Creds.SeerrPassword = need("SEERR_PASSWORD", "")
	c.Creds.QBittorrentUser = need("QBITTORRENT_USERNAME", "")
	c.Creds.QBittorrentPassword = need("QBITTORRENT_PASSWORD", "")
	c.Webhooks.Sonarr = need("WEBHOOK_SECRET_SONARR", "")
	c.Webhooks.Radarr = need("WEBHOOK_SECRET_RADARR", "")
	c.Webhooks.Seerr = need("WEBHOOK_SECRET_SEERR", "")
	c.Webhooks.Jellyfin = need("WEBHOOK_SECRET_JELLYFIN", "")
	c.ActionKey = r.req("ACTION_HMAC_KEY")
	c.LibraryRoot = r.str("LIBRARY_ROOT", "/data/media/books")
	c.KavitaBookLibrary = int(r.num("KAVITA_BOOK_LIBRARY_ID", 2))
	for _, name := range strings.Split(r.str("PUBLIC_TORRENT_INDEXERS", ""), ",") {
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
			c.PublicTorrentIndexers = append(c.PublicTorrentIndexers, name)
		}
	}

	var errs []string
	if len(r.missing) > 0 {
		errs = append(errs, "missing "+strings.Join(r.missing, ", "))
	}
	if len(r.bad) > 0 {
		errs = append(errs, "invalid "+strings.Join(r.bad, ", "))
	}
	if len(c.ActionKey) > 0 && len(c.ActionKey) < 32 {
		errs = append(errs, "ACTION_HMAC_KEY must be at least 32 characters")
	}
	if len(errs) > 0 {
		return c, errors.New("config: " + strings.Join(errs, "; "))
	}
	return c, nil
}

func (c Config) String() string {
	return fmt.Sprintf("backends=%s llm=%s:%s guild=%s", c.Backends, c.LLM.Provider, c.LLM.Model, c.Discord.GuildID)
}
