package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfiguredHomePaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, setting := range []struct{ key, value, relative string }{
		{"AL_LIBRARY_PATH", "~/Music", "Music"},
		{"AL_CLIENT_DB", "~/.config/audioloader/db", ".config/audioloader/db"},
		{"AL_SOLOIST_YIELD_PATH", "~/.local/share/audioloader/soloist/alsa.yield", ".local/share/audioloader/soloist/alsa.yield"},
	} {
		t.Run(setting.key, func(t *testing.T) {
			t.Setenv(setting.key, setting.value)
			got := expandHomePath(getEnv(setting.key, ""))
			want := filepath.Join(home, setting.relative)
			if got != want {
				t.Fatalf("expanded path = %q, want %q", got, want)
			}
		})
	}
	for _, path := range []string{"/srv/music", "relative/music", "~another-user/Music", ""} {
		if got := expandHomePath(path); got != path {
			t.Errorf("path %q changed to %q", path, got)
		}
	}
	if got := expandHomePath("~"); got != home {
		t.Errorf("home path = %q, want %q", got, home)
	}
	// Cover lookup resolves an artist folder relative to the configured library.
	cover := filepath.Join(home, "Music", "Artist", "folder.jpg")
	if err := os.MkdirAll(filepath.Dir(cover), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cover, []byte("cover fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	resolved := filepath.Join(expandHomePath("~/Music"), "Artist", "folder.jpg")
	if _, err := os.Stat(resolved); err != nil {
		t.Fatalf("configured library cannot resolve the existing cover: %v", err)
	}
}

func TestClientDBDefaultAndOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AL_CLIENT_DB", "")
	if err := os.Unsetenv("AL_CLIENT_DB"); err != nil {
		t.Fatal(err)
	}
	if got, want := configuredClientDB(), filepath.Join(home, ".config", "audioloader", "db"); got != want {
		t.Fatalf("default database = %q, want %q", got, want)
	}
	for _, override := range []string{"~/existing-db", filepath.Join(home, "custom-db")} {
		t.Setenv("AL_CLIENT_DB", override)
		if got, want := configuredClientDB(), expandHomePath(override); got != want {
			t.Fatalf("configured database = %q, want %q", got, want)
		}
	}
}
