package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmbeddedWebWithoutRuntimeFiles(t *testing.T) {
	t.Setenv("AL_APP_NAME", "audioloader")
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(previous); err != nil {
			t.Error(err)
		}
	})
	handler := staticHandler()
	checkFiles := func() {
		err := fs.WalkDir(webFiles, ".", func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			requestPath := "/static/" + name
			if name == "index.html" {
				requestPath = "/static/"
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, (&url.URL{Path: requestPath}).String(), nil))
			if name == "app-config.json" {
				var config map[string]string
				if err := json.Unmarshal(response.Body.Bytes(), &config); err != nil || response.Code != http.StatusOK || config["servicesBasePath"] != "" || config["appName"] != "audioloader" {
					t.Errorf("runtime config mismatch: status=%d body=%s error=%v", response.Code, response.Body.String(), err)
				}
				return nil
			}
			want, err := fs.ReadFile(webFiles, name)
			if err != nil {
				return err
			}
			if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), want) {
				t.Errorf("%s: status=%d, embedded content mismatch", requestPath, response.Code)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	checkFiles()
	// Disk files must not override the binary's embedded resources.
	if err := os.MkdirAll(filepath.Join("static", "assets"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"index.html", "app-config.json", "assets/vinyl.webp"} {
		if err := os.WriteFile(filepath.Join("static", name), []byte("disk override"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	checkFiles()
	config, err := fs.ReadFile(webFiles, "app-config.json")
	if err != nil || !bytes.Contains(config, []byte(`"servicesBasePath": ""`)) {
		t.Fatalf("embedded config must use same-origin API: %s (%v)", config, err)
	}
	for _, path := range []string{"/static/missing.js", "/static/../go.mod", "/static/.env"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("%s: status=%d, want 404", path, response.Code)
		}
	}
}

func TestRuntimeAppName(t *testing.T) {
	for _, name := range []string{"", "   ", "Music room", `Zene <&> "音楽"`} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("AL_APP_NAME", name)
			handler := staticHandler()
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/static/app-config.json", nil))
			var config map[string]string
			if err := json.Unmarshal(response.Body.Bytes(), &config); err != nil {
				t.Fatal(err)
			}
			want := strings.TrimSpace(name)
			if want == "" {
				want = "audioloader"
			}
			if response.Code != http.StatusOK || config["appName"] != want || config["servicesBasePath"] != "" {
				t.Fatalf("unexpected runtime config: status=%d config=%v", response.Code, config)
			}
			if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("unexpected config headers: %v", response.Header())
			}
			head := httptest.NewRecorder()
			handler.ServeHTTP(head, httptest.NewRequest(http.MethodHead, "/static/app-config.json", nil))
			if head.Code != http.StatusOK || head.Body.Len() != 0 {
				t.Fatalf("HEAD config: status=%d body=%s", head.Code, head.Body.String())
			}
		})
	}
}

func TestEmbeddedFallbackCoverSupportsHeadAndRange(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		response := httptest.NewRecorder()
		serveFallbackCover(response, httptest.NewRequest(method, "/cover", nil))
		if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "image/") {
			t.Fatalf("%s cover: status=%d type=%q", method, response.Code, response.Header().Get("Content-Type"))
		}
		if method == http.MethodGet && !bytes.Equal(response.Body.Bytes(), fallbackCover) {
			t.Fatal("fallback cover content mismatch")
		}
		if method == http.MethodHead && response.Body.Len() != 0 {
			t.Fatal("HEAD returned a response body")
		}
	}
	request := httptest.NewRequest(http.MethodGet, "/cover", nil)
	request.Header.Set("Range", "bytes=0-3")
	response := httptest.NewRecorder()
	serveFallbackCover(response, request)
	if response.Code != http.StatusPartialContent || !bytes.Equal(response.Body.Bytes(), fallbackCover[:4]) {
		t.Fatal("fallback cover range request failed")
	}
}
