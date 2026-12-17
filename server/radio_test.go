package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type radioTestTransport func(*http.Request) (*http.Response, error)

func (transport radioTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestSearchRadioEncodesPattern(t *testing.T) {
	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })

	for _, pattern := range []string{"Example Radio", "rock & roll", "C++ radio", "rádió café", "radio?#%&name_exact=true"} {
		t.Run(pattern, func(t *testing.T) {
			called := false
			http.DefaultTransport = radioTestTransport(func(req *http.Request) (*http.Response, error) {
				called = true
				if strings.ContainsAny(req.URL.RawQuery, " \t\r\n") {
					t.Errorf("unescaped whitespace in outgoing URL: %q", req.URL.String())
				}
				query := req.URL.Query()
				if query.Get("name") != pattern || query.Get("name_exact") != "false" || len(query) != 2 || req.URL.Fragment != "" {
					t.Errorf("search pattern changed the outgoing query: %q", req.URL.String())
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`[{"name":"Test station","bitrate":128,"stationuuid":"test-station"}]`)),
					Header:     make(http.Header),
				}, nil
			})

			req := httptest.NewRequest(http.MethodGet, "/search_radio?"+url.Values{"pattern": {pattern}}.Encode(), nil)
			response := httptest.NewRecorder()
			searchRadioHandler(response, req)
			if !called {
				t.Fatal("radio API was not called")
			}
			if response.Code != http.StatusOK {
				t.Fatalf("search returned HTTP %d: %s", response.Code, response.Body.String())
			}
			var content Content
			if err := json.Unmarshal(response.Body.Bytes(), &content); err != nil {
				t.Fatal(err)
			}
			if len(content.Tree) != 1 || content.Tree[0].UUID != "test-station" {
				t.Fatalf("unexpected search results: %+v", content.Tree)
			}
		})
	}
}

func TestRemoveFolderAndRadioHistory(t *testing.T) {
	previousDB := clientDB
	clientDB = t.TempDir()
	t.Cleanup(func() { clientDB = previousDB })
	if err := writeData("guest", "history", ClientData{History: []string{"Artist/Album"}}); err != nil {
		t.Fatal(err)
	}
	if err := writeData("guest", "radio_history", ClientData{
		RadioHistory: []string{"station"},
		Stations:     map[string]StationData{"station": {URL: "https://radio.example/live", Name: "Radio"}},
	}); err != nil {
		t.Fatal(err)
	}
	invalid := httptest.NewRecorder()
	removeHistoryHandler(invalid, httptest.NewRequest(http.MethodGet, "/remove_history?url=https://example.test/album", nil))
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("URL-only history request returned %d", invalid.Code)
	}
	for _, query := range []string{"directory=Artist%2FAlbum", "stationuuid=station&url=https://radio.example/live"} {
		response := httptest.NewRecorder()
		removeHistoryHandler(response, httptest.NewRequest(http.MethodGet, "/remove_history?"+query, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("history removal failed: %d %s", response.Code, response.Body.String())
		}
	}
	folders, err := readData("guest", "history")
	if err != nil || len(folders.History) != 0 {
		t.Fatalf("folder history not updated: %+v (%v)", folders, err)
	}
	radio, err := readData("guest", "radio_history")
	if err != nil || len(radio.RadioHistory) != 0 || len(radio.Stations) != 0 {
		t.Fatalf("radio history not updated: %+v (%v)", radio, err)
	}
}
