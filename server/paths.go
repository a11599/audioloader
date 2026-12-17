package main

import (
	"os"
	"path/filepath"
	"strings"
)

func configuredClientDB() string {
	return expandHomePath(getEnv("AL_CLIENT_DB", filepath.Join(getEnv("HOME", "/tmp"), ".config", "audioloader", "db")))
}

// systemd EnvironmentFile values do not receive shell tilde expansion.
func expandHomePath(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if path == "~" {
		return home
	}
	return filepath.Join(home, path[2:])
}
