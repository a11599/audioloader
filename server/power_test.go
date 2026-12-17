package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestPowerActions(t *testing.T) {
	for action, command := range map[string]string{"off": "poweroff", "reboot": "reboot"} {
		t.Run(action, func(t *testing.T) {
			calls := 0
			handler := newPowerHandler(func(ctx context.Context, name string, args ...string) error {
				calls++
				if name != "sudo" || !reflect.DeepEqual(args, []string{"-n", "systemctl", "--no-block", command}) {
					t.Fatalf("unexpected command: %s %v", name, args)
				}
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("power action has no deadline")
				}
				return nil
			})
			request := httptest.NewRequest(http.MethodPost, "http://audio-server/power", strings.NewReader(`{"action":"`+action+`"}`))
			request.Header.Set("Origin", "http://audio-server")
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler(response, request)
			if response.Code != http.StatusAccepted || calls != 1 {
				t.Fatalf("status=%d calls=%d body=%s", response.Code, calls, response.Body.String())
			}
		})
	}
}

func TestPowerRejectsInvalidRequestsWithoutExecuting(t *testing.T) {
	for _, test := range []struct {
		name, method, body, contentType, origin, fetchSite string
		status                                             int
	}{
		{"get", "GET", `{"action":"off"}`, "application/json", "", "", 405},
		{"foreign origin", "POST", `{"action":"off"}`, "application/json", "https://example.test", "", 403},
		{"null origin", "POST", `{"action":"off"}`, "application/json", "null", "", 403},
		{"different port", "POST", `{"action":"off"}`, "application/json", "http://audio-server:9999", "", 403},
		{"cross site", "POST", `{"action":"off"}`, "application/json", "", "cross-site", 403},
		{"form", "POST", "action=off", "application/x-www-form-urlencoded", "", "", 415},
		{"invalid json", "POST", "{", "application/json", "", "", 400},
		{"unknown field", "POST", `{"action":"off","command":"anything"}`, "application/json", "", "", 400},
		{"two objects", "POST", `{"action":"off"}{}`, "application/json", "", "", 400},
		{"shell command", "POST", `{"action":"reboot; echo invalid"}`, "application/json", "", "", 400},
		{"missing action", "POST", `{}`, "application/json", "", "", 400},
		{"removed sleep action", "POST", `{"action":"sleep"}`, "application/json", "", "", 400},
		{"oversized", "POST", `{"action":"` + strings.Repeat("a", 2048) + `"}`, "application/json", "", "", 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := newPowerHandler(func(context.Context, string, ...string) error {
				t.Fatal("invalid request executed a power command")
				return nil
			})
			request := httptest.NewRequest(test.method, "http://audio-server/power", strings.NewReader(test.body))
			request.Header.Set("Content-Type", test.contentType)
			request.Header.Set("Origin", test.origin)
			request.Header.Set("Sec-Fetch-Site", test.fetchSite)
			response := httptest.NewRecorder()
			handler(response, request)
			if response.Code != test.status {
				t.Fatalf("status=%d want %d: %s", response.Code, test.status, response.Body.String())
			}
		})
	}
}

func TestPowerReportsCommandFailure(t *testing.T) {
	handler := newPowerHandler(func(context.Context, string, ...string) error { return errors.New("permission denied") })
	request := httptest.NewRequest(http.MethodPost, "/power", strings.NewReader(`{"action":"reboot"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler(response, request)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "permissions") {
		t.Fatalf("command failure not reported: %d %s", response.Code, response.Body.String())
	}
}
