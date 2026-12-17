package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestHTTPFailureLogsIdentifyRequestWithoutRawQuery(t *testing.T) {
	for _, status := range []int{200, 400, 500} {
		var logs bytes.Buffer
		handler := logHTTPFailures(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if status >= 400 {
				http.Error(w, "Failed to list files", status)
				return
			}
			_, _ = w.Write([]byte("ok"))
		}), zerolog.New(&logs))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("GET", "/ls?directory=Artist&mpd_server=localhost:6600&client_id=guest&token=private-value", nil))
		if response.Code != status {
			t.Fatalf("logging changed HTTP status: %d, want %d", response.Code, status)
		}
		if status == 200 {
			if logs.Len() != 0 || response.Body.String() != "ok" {
				t.Fatalf("successful request was logged or changed: %s %s", logs.String(), response.Body.String())
			}
			continue
		}
		var event map[string]interface{}
		if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event["path"] != "/ls" || event["status"] != float64(status) || event["directory"] != "Artist" || event["response"] != "Failed to list files" {
			t.Fatalf("failure lacks request context: %v", event)
		}
		if strings.Contains(logs.String(), "private-value") || response.Body.String() != "Failed to list files\n" {
			t.Fatalf("logging exposed the query or changed the response: %s", logs.String())
		}
	}
}

func TestHTTPFailureResponseDetailIsBounded(t *testing.T) {
	var logs bytes.Buffer
	body := strings.Repeat("x", 1000)
	handler := logHTTPFailures(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, body, 500)
	}), zerolog.New(&logs))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("GET", "/ls", nil))
	var event map[string]interface{}
	if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if len(event["response"].(string)) != 512 || response.Body.String() != body+"\n" {
		t.Fatal("log detail must be bounded without truncating the HTTP response")
	}
}
