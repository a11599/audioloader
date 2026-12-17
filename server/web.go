package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"strings"
	"time"
)

// Build the frontend with svelte-frontend/build.sh before compiling the server.
//
//go:embed static
var embeddedWeb embed.FS

var webFiles = func() fs.FS {
	files, err := fs.Sub(embeddedWeb, "static")
	if err != nil {
		panic(err)
	}
	return files
}()

var fallbackCover = func() []byte {
	image, err := fs.ReadFile(webFiles, "assets/vinyl.webp")
	if err != nil {
		panic(err)
	}
	return image
}()

func staticHandler() http.Handler {
	files := http.StripPrefix("/static/", http.FileServer(http.FS(webFiles)))
	appName := strings.TrimSpace(getEnv("AL_APP_NAME", "audioloader"))
	if appName == "" {
		appName = "audioloader"
	}
	config, err := json.Marshal(struct {
		ServicesBasePath string `json:"servicesBasePath"`
		AppName          string `json:"appName"`
	}{AppName: appName})
	if err != nil {
		panic(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/static/app-config.json" {
			// Runtime settings must reflect the service environment after a restart.
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			http.ServeContent(w, r, "app-config.json", time.Time{}, bytes.NewReader(config))
			return
		}
		files.ServeHTTP(w, r)
	})
}

func serveFallbackCover(w http.ResponseWriter, r *http.Request) {
	http.ServeContent(w, r, "vinyl.webp", time.Time{}, bytes.NewReader(fallbackCover))
}
