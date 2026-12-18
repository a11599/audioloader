package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPowerActions(t *testing.T) {
	for action, command := range map[string]string{"off": "poweroff", "reboot": "reboot"} {
		t.Run(action, func(t *testing.T) {
			calls := 0
			prepared := false
			handler := newPowerHandler(func(ctx context.Context, name string, args ...string) error {
				if !prepared {
					t.Fatal("power action executed before playback was paused")
				}
				calls++
				if name != "sudo" || !reflect.DeepEqual(args, []string{"-n", "systemctl", "--no-block", command}) {
					t.Fatalf("unexpected command: %s %v", name, args)
				}
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("power action has no deadline")
				}
				return nil
			}, func(context.Context) error { prepared = true; return nil })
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

func TestPowerPreparesMPDPlayback(t *testing.T) {
	for _, test := range []struct {
		name, state, file, reject string
		commands                  []string
	}{
		{"local", "play", "Artist/Album/Track.flac", "", []string{"status", "currentsong", "pause 1"}},
		{"HTTP radio", "play", "http://radio.example/live", "", []string{"status", "currentsong", "stop"}},
		{"HTTPS radio", "play", "https://radio.example/live", "", []string{"status", "currentsong", "stop"}},
		{"paused", "pause", "Artist/Album/Track.flac", "", []string{"status"}},
		{"stopped", "stop", "Artist/Album/Track.flac", "", []string{"status"}},
		{"pause failure", "play", "Artist/Album/Track.flac", "pause 1", []string{"status", "currentsong", "pause 1"}},
		{"stop failure", "play", "https://radio.example/live", "stop", []string{"status", "currentsong", "stop"}},
		{"status failure", "play", "", "status", []string{"status"}},
		{"song failure", "play", "", "currentsong", []string{"status", "currentsong"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			client.SetDeadline(time.Now().Add(2 * time.Second))
			server.SetDeadline(time.Now().Add(2 * time.Second))
			done := make(chan []string, 1)
			go func() {
				var commands []string
				scanner := bufio.NewScanner(server)
				for scanner.Scan() {
					command := scanner.Text()
					commands = append(commands, command)
					if command == test.reject {
						fmt.Fprint(server, "ACK [5@0] {} fixture rejection\n")
						continue
					}
					switch command {
					case "status":
						fmt.Fprintf(server, "state: %s\n", test.state)
					case "currentsong":
						fmt.Fprintf(server, "file: %s\n", test.file)
					}
					fmt.Fprint(server, "OK\n")
				}
				done <- commands
			}()
			err := pauseMPDForPower(&mpdAudioConnection{conn: client, text: textproto.NewConn(client)})
			client.Close()
			if (err != nil) != (test.reject != "") {
				t.Fatalf("unexpected preparation error: %v", err)
			}
			if commands := <-done; !reflect.DeepEqual(commands, test.commands) {
				t.Fatalf("unexpected playback/queue changes: %v, want %v", commands, test.commands)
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
			}, func(context.Context) error {
				t.Fatal("invalid request changed playback")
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
	handler := newPowerHandler(func(context.Context, string, ...string) error { return errors.New("permission denied") }, func(context.Context) error { return nil })
	request := httptest.NewRequest(http.MethodPost, "/power", strings.NewReader(`{"action":"reboot"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler(response, request)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "permissions") {
		t.Fatalf("command failure not reported: %d %s", response.Code, response.Body.String())
	}
}

func TestPowerContinuesWhenPlaybackCannotPause(t *testing.T) {
	for _, action := range []string{"off", "reboot"} {
		t.Run(action, func(t *testing.T) {
			calls := 0
			var playbackCtx context.Context
			handler := newPowerHandler(func(ctx context.Context, _ string, _ ...string) error {
				calls++
				if playbackCtx == nil || ctx == playbackCtx || ctx.Err() != nil {
					t.Fatal("power command must follow playback preparation with its own usable context")
				}
				return nil
			}, func(ctx context.Context) error {
				playbackCtx = ctx
				return context.DeadlineExceeded
			})
			request := httptest.NewRequest(http.MethodPost, "/power", strings.NewReader(`{"action":"`+action+`"}`))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler(response, request)
			if response.Code != http.StatusAccepted || calls != 1 {
				t.Fatalf("power action did not continue after playback failure: status=%d calls=%d body=%s", response.Code, calls, response.Body.String())
			}
		})
	}
}
