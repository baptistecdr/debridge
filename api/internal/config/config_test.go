package config

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func baseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DEBRIDGE_ALLDEBRID_API_KEY", "k")
	t.Setenv("DEBRIDGE_AUTH_MODE", "none")
}

func TestExcludeDefault(t *testing.T) {
	baseEnv(t)
	t.Setenv("DEBRIDGE_EXCLUDE", "")
	if err := os.Unsetenv("DEBRIDGE_EXCLUDE"); err != nil {
		t.Fatal(err)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ExcludePatterns != nil {
		t.Fatalf("got %q, want nothing excluded by default", c.ExcludePatterns)
	}
}

func TestExcludeOverride(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want []string
	}{
		{"", nil},
		{" *.NFO , Sample*,,*.txt ", []string{"*.nfo", "sample*", "*.txt"}},
	} {
		baseEnv(t)
		t.Setenv("DEBRIDGE_EXCLUDE", tc.env)
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(c.ExcludePatterns, tc.want) {
			t.Fatalf("DEBRIDGE_EXCLUDE=%q: got %q, want %q", tc.env, c.ExcludePatterns, tc.want)
		}
	}
}

func TestExcludeInvalid(t *testing.T) {
	for _, p := range []string{"[abc", "sub/*.nfo"} {
		baseEnv(t)
		t.Setenv("DEBRIDGE_EXCLUDE", "*.nfo,"+p)
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "DEBRIDGE_EXCLUDE") {
			t.Fatalf("pattern %q: got %v, want a DEBRIDGE_EXCLUDE error", p, err)
		}
	}
}

// Non-positive intervals would panic (time.NewTicker) or hammer AllDebrid.
func TestNonPositiveDurationsAreRejected(t *testing.T) {
	for key, val := range map[string]string{
		"DEBRIDGE_POLL_INTERVAL":        "0s",
		"DEBRIDGE_RETRY_BASE_DELAY":     "-1s",
		"DEBRIDGE_CLEANUP_INTERVAL":     "0s",
		"DEBRIDGE_PENDING_TIMEOUT_DAYS": "0",
	} {
		baseEnv(t)
		t.Setenv(key, val)
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s=%s: got %v, want a %s error", key, val, err, key)
		}
	}
}
