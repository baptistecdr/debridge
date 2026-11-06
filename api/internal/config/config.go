// Package config loads Debridge settings from environment variables.
package config

import (
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

type AuthMode string

const (
	// AuthCloudflare validates the Cloudflare Access JWT on every API request.
	AuthCloudflare AuthMode = "cloudflare"
	// AuthNone disables authentication. Local development only.
	AuthNone AuthMode = "none"
)

type Config struct {
	Listen        string
	MetricsListen string // address of the Prometheus metrics endpoint; empty = disabled
	DBPath        string

	AuthMode         AuthMode
	CFTeamDomain     string // e.g. myteam.cloudflareaccess.com
	CFAudience       string // Application Audience (AUD) tag
	AllDebridKey     string
	AllDebridBaseURL string

	Aria2URL    string
	Aria2Secret string
	Aria2Dir    string // base download directory; empty = aria2 default

	PollInterval    time.Duration // how often pending items are checked
	MaxRetries      int           // errors tolerated per stage before an item is marked failed
	Workers         int           // items processed concurrently
	RetryBaseDelay  time.Duration // first retry delay, doubled each time
	RetentionDays   int           // finished/failed items older than this are deleted
	PendingTimeout  time.Duration // pending items older than this are marked failed
	CleanupInterval time.Duration
	ExcludePatterns []string // lower-case globs of file names never sent to aria2
}

func Load() (*Config, error) {
	c := &Config{
		Listen:           env("DEBRIDGE_LISTEN", ":8080"),
		MetricsListen:    os.Getenv("DEBRIDGE_METRICS_LISTEN"),
		DBPath:           env("DEBRIDGE_DB_PATH", "debridge.db"),
		AuthMode:         AuthMode(env("DEBRIDGE_AUTH_MODE", string(AuthCloudflare))),
		CFTeamDomain:     strings.TrimPrefix(strings.TrimPrefix(os.Getenv("DEBRIDGE_CF_TEAM_DOMAIN"), "https://"), "http://"),
		CFAudience:       os.Getenv("DEBRIDGE_CF_AUD"),
		AllDebridKey:     os.Getenv("DEBRIDGE_ALLDEBRID_API_KEY"),
		AllDebridBaseURL: env("DEBRIDGE_ALLDEBRID_BASE_URL", "https://api.alldebrid.com"),
		Aria2URL:         env("DEBRIDGE_ARIA2_URL", "http://localhost:6800/jsonrpc"),
		Aria2Secret:      os.Getenv("DEBRIDGE_ARIA2_SECRET"),
		Aria2Dir:         strings.TrimRight(os.Getenv("DEBRIDGE_ARIA2_DIR"), "/"),
	}
	c.CFTeamDomain = strings.TrimRight(c.CFTeamDomain, "/")

	var err error
	if c.PollInterval, err = duration("DEBRIDGE_POLL_INTERVAL", 30*time.Second); err != nil {
		return nil, err
	}
	if c.RetryBaseDelay, err = duration("DEBRIDGE_RETRY_BASE_DELAY", 30*time.Second); err != nil {
		return nil, err
	}
	if c.CleanupInterval, err = duration("DEBRIDGE_CLEANUP_INTERVAL", time.Hour); err != nil {
		return nil, err
	}
	if c.MaxRetries, err = integer("DEBRIDGE_MAX_RETRIES", 5); err != nil {
		return nil, err
	}
	if c.RetentionDays, err = integer("DEBRIDGE_RETENTION_DAYS", 7); err != nil {
		return nil, err
	}
	if c.Workers, err = integer("DEBRIDGE_WORKERS", 4); err != nil {
		return nil, err
	}
	pendingDays, err := integer("DEBRIDGE_PENDING_TIMEOUT_DAYS", 3)
	if err != nil {
		return nil, err
	}
	c.PendingTimeout = time.Duration(pendingDays) * 24 * time.Hour
	c.ExcludePatterns = excludePatterns()
	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) validate() error {
	var problems []string
	if c.AllDebridKey == "" {
		problems = append(problems, "DEBRIDGE_ALLDEBRID_API_KEY is required")
	}
	switch c.AuthMode {
	case AuthCloudflare:
		if c.CFTeamDomain == "" || c.CFAudience == "" {
			problems = append(problems, "DEBRIDGE_CF_TEAM_DOMAIN and DEBRIDGE_CF_AUD are required when DEBRIDGE_AUTH_MODE=cloudflare")
		}
	case AuthNone:
	default:
		problems = append(problems, fmt.Sprintf("DEBRIDGE_AUTH_MODE must be %q or %q", AuthCloudflare, AuthNone))
	}
	if c.MaxRetries < 1 {
		problems = append(problems, "DEBRIDGE_MAX_RETRIES must be >= 1")
	}
	if c.RetentionDays < 1 {
		problems = append(problems, "DEBRIDGE_RETENTION_DAYS must be >= 1")
	}
	for _, d := range []struct {
		key string
		val time.Duration
	}{
		{"DEBRIDGE_POLL_INTERVAL", c.PollInterval},
		{"DEBRIDGE_RETRY_BASE_DELAY", c.RetryBaseDelay},
		{"DEBRIDGE_CLEANUP_INTERVAL", c.CleanupInterval},
	} {
		if d.val <= 0 {
			problems = append(problems, d.key+" must be > 0")
		}
	}
	if c.PendingTimeout < 24*time.Hour {
		problems = append(problems, "DEBRIDGE_PENDING_TIMEOUT_DAYS must be >= 1")
	}
	if c.Workers < 1 || c.Workers > 32 {
		problems = append(problems, "DEBRIDGE_WORKERS must be between 1 and 32")
	}
	for _, p := range c.ExcludePatterns {
		if _, err := path.Match(p, ""); err != nil || strings.Contains(p, "/") {
			problems = append(problems, fmt.Sprintf("DEBRIDGE_EXCLUDE: %q is not a valid file name pattern", p))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("invalid configuration: %s", strings.Join(problems, "; "))
	}
	return nil
}

// excludePatterns reads DEBRIDGE_EXCLUDE, a comma-separated list of globs
// matched against file names, ignoring case. Unset, nothing is excluded.
func excludePatterns() []string {
	var out []string
	for p := range strings.SplitSeq(os.Getenv("DEBRIDGE_EXCLUDE"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, strings.ToLower(p))
		}
	}
	return out
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func duration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}

func integer(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return n, nil
}
