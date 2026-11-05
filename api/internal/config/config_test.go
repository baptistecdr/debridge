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
