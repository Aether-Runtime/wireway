package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEffectivePath(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	cfg := Config{Path: "/usr/bin:/bin"}

	// Absent bin directory leaves PATH unchanged.
	if got := cfg.EffectivePath(); got != "/usr/bin:/bin" {
		t.Fatalf("got %q, want unchanged PATH", got)
	}

	// Existing <ConfigDir>/bin is prepended.
	bin := filepath.Join(xdg, "wireway", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	want := bin + string(os.PathListSeparator) + "/usr/bin:/bin"
	if got := cfg.EffectivePath(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// Already on PATH is not duplicated.
	cfg.Path = "/usr/bin" + string(os.PathListSeparator) + bin
	if got := cfg.EffectivePath(); got != cfg.Path {
		t.Fatalf("got %q, want no duplicate", got)
	}
}
