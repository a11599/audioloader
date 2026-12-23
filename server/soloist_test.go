package main

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func waitSoloist(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for Soloist state")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSoloistExpandsHomeRelativeYieldPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	s := newSoloistClient("ws://127.0.0.1:9878", "~/.local/share/audioloader/soloist/alsa.yield", "", "localhost", "6600")
	want := filepath.Join(home, ".local/share/audioloader/soloist/alsa.yield")
	if s.yieldPath != want {
		t.Fatalf("yield path = %q, want %q", s.yieldPath, want)
	}
}

type fakeSoloist struct {
	client        *soloistClient
	conn          *websocket.Conn
	mu            sync.Mutex
	commands      []string
	payloads      []map[string]interface{}
	reject        bool
	rejectCommand string
	stops         atomic.Int32
}

func newFakeSoloist(t *testing.T) *fakeSoloist {
	t.Helper()
	f := &fakeSoloist{}
	connected := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(websocket.Handler(func(conn *websocket.Conn) {
		connected <- conn
		_ = websocket.JSON.Send(conn, map[string]interface{}{"type": "auth_state", "logged_in": true, "is_active": false})
		for {
			var command map[string]interface{}
			if websocket.JSON.Receive(conn, &command) != nil {
				return
			}
			name, _ := command["command"].(string)
			f.mu.Lock()
			f.commands = append(f.commands, name)
			f.payloads = append(f.payloads, command)
			reject := f.reject || name == f.rejectCommand
			f.mu.Unlock()
			if name == "get_state" {
				_ = websocket.JSON.Send(conn, map[string]interface{}{"type": "playback_state", "status": "paused", "is_active": false})
			} else if reject {
				_ = websocket.JSON.Send(conn, map[string]interface{}{"type": "error", "message": "test command rejected"})
			} else {
				_ = websocket.JSON.Send(conn, map[string]interface{}{"type": "command_result", "command": name})
				switch name {
				case "pause":
					_ = websocket.JSON.Send(conn, map[string]interface{}{"type": "playback_changed", "status": "paused"})
				case "play":
					_ = websocket.JSON.Send(conn, map[string]interface{}{"type": "playback_changed", "status": "playing"})
				}
			}
		}
	}))
	t.Cleanup(server.Close)
	directory := t.TempDir()
	f.client = newSoloistClient("ws"+strings.TrimPrefix(server.URL, "http"), filepath.Join(directory, "alsa.yield"), filepath.Join(directory, "soloist.pid"), "127.0.0.1", "6600")
	f.client.stopLocal = func() error { f.stops.Add(1); return nil }
	f.client.waitRelease = func(context.Context) error { return nil }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.client.run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case f.conn = <-connected:
	case <-time.After(2 * time.Second):
		t.Fatal("Soloist did not connect")
	}
	waitSoloist(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.client.mu.Lock()
		defer f.client.mu.Unlock()
		return len(f.commands) > 0 && f.client.loggedIn && f.client.status == "paused"
	})
	return f
}

func (f *fakeSoloist) emit(t *testing.T, event interface{}) {
	t.Helper()
	if err := websocket.JSON.Send(f.conn, event); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeSoloist) play(t *testing.T) {
	t.Helper()
	var event map[string]interface{}
	err := json.Unmarshal([]byte(`{
  "type":"playback_state", "status":"playing", "is_active":true, "volume":65,
  "item":{"uri":"spotify:track:example", "decorations":{
    "identity":{"name":"Example song"}, "playback":{"duration_ms":210000},
    "parent":{"entity":{"decorations":{"identity":{"name":"Example album"}}}},
    "creators":[{"entity":{"decorations":{"identity":{"name":"First artist"}}}},
                {"entity":{"decorations":{"identity":{"name":"Second artist"}}}}],
    "visual_identity":{"cover":[{"url":"https://example.test/small.jpg","size":"small"},
                                  {"url":"https://example.test/large.jpg","size":"large"}]}
  }}, "position":{"position_ms":45000,"speed":1}
}`), &event)
	if err != nil {
		t.Fatal(err)
	}
	f.emit(t, event)
	waitSoloist(t, func() bool { _, selected := f.client.snapshot(); return selected })
}

func TestSoloistPauseBeforePower(t *testing.T) {
	for _, test := range []struct {
		name, status              string
		active, reject, wantPause bool
	}{
		{"playing", "playing", true, false, true},
		{"buffering", "buffering", true, false, true},
		{"paused", "paused", true, false, false},
		{"another device", "playing", false, false, false},
		{"pause rejected", "playing", true, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFakeSoloist(t)
			f.play(t)
			f.client.mu.Lock()
			f.client.status, f.client.deviceActive = test.status, test.active
			f.client.mu.Unlock()
			f.mu.Lock()
			before := len(f.commands)
			f.reject = test.reject
			f.mu.Unlock()
			active, err := f.client.pauseForPower(context.Background())
			if active != test.active || (err != nil) != test.reject {
				t.Fatalf("active=%v error=%v", active, err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			want := []string{}
			if test.wantPause {
				want = []string{"pause"}
			}
			if got := f.commands[before:]; strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("unexpected Spotify commands (must not seek or stop): %v", got)
			}
		})
	}
	var disabled *soloistClient
	if active, err := disabled.pauseForPower(context.Background()); active || err != nil {
		t.Fatalf("disabled Soloist: active=%v error=%v", active, err)
	}
}

func TestSoloistPulseFixedVolumeResetsRemoteChanges(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	directory := filepath.Dir(f.client.yieldPath)
	for name, data := range map[string]string{"audio-backend": "pulse\n", "fixed-volume": "100\n"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	f.emit(t, map[string]interface{}{"type": "volume_changed", "volume": 20})
	waitSoloist(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		for i, command := range f.commands {
			if command == "set_volume" && f.payloads[i]["volume"] == float64(100) {
				return true
			}
		}
		return false
	})
	f.emit(t, map[string]interface{}{"type": "volume_changed", "volume": 100})
}

func TestSoloistHeartbeatAfterCommandDeadline(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	// Soloist periodically pings idle control clients. A command's write
	// deadline must not expire the automatic pong sent by the receive loop.
	time.Sleep(3100 * time.Millisecond)
	f.conn.PayloadType = websocket.PingFrame
	if _, err := f.conn.Write([]byte("heartbeat")); err != nil {
		t.Fatal(err)
	}
	f.conn.PayloadType = websocket.TextFrame
	f.emit(t, map[string]interface{}{"type": "position_sync", "position": map[string]interface{}{"position_ms": 60000, "speed": 1}})
	waitSoloist(t, func() bool {
		f.client.mu.Lock()
		defer f.client.mu.Unlock()
		return f.client.position.PositionMS >= 60000 && f.client.selected
	})
	if f.stops.Load() != 1 {
		t.Fatalf("heartbeat triggered another audio takeover: %d", f.stops.Load())
	}
	if _, err := os.Stat(f.client.yieldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("heartbeat released the audio device: %v", err)
	}
}

func TestSoloistReceivesFragmentedAndEmptyFrames(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprintf("empty_frame_%t", empty), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, buf, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				digest := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
				_, _ = fmt.Fprintf(buf, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(digest[:]))
				// Write the wire frames directly: the test library's writer always
				// sets FIN, so it cannot produce a fragmented server message.
				frame := func(op byte, data string) {
					_, _ = buf.Write([]byte{op, byte(len(data))})
					_, _ = buf.WriteString(data)
				}
				if empty {
					frame(0x81, "")
				}
				frame(0x01, `{"type":"playback_state",`)
				frame(0x89, "heartbeat") // Control frames may interrupt fragments.
				frame(0x80, `"status":"playing","item":{"uri":"spotify:track:fragmented"}}`)
				frame(0x81, `{"type":"position_sync","position":{"position_ms":60000,"speed":1}}`)
				_ = buf.Flush()
				_, _ = io.Copy(io.Discard, conn)
			}))
			t.Cleanup(server.Close)
			directory := t.TempDir()
			client := newSoloistClient("ws"+strings.TrimPrefix(server.URL, "http"), filepath.Join(directory, "alsa.yield"), "", "localhost", "6600")
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { client.run(ctx); close(done) }()
			t.Cleanup(func() { cancel(); <-done })
			waitSoloist(t, func() bool {
				client.mu.Lock()
				defer client.mu.Unlock()
				return client.connected && client.status == "playing" && client.item.URI == "spotify:track:fragmented" && client.position.PositionMS >= 60000
			})
		})
	}
}

func TestSoloistTakeoverAndMetadataWithoutBrowser(t *testing.T) {
	f := newFakeSoloist(t)
	if err := os.WriteFile(f.client.yieldPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	f.play(t)
	if f.stops.Load() != 1 {
		t.Fatalf("MPD stopped %d times, expected one takeover", f.stops.Load())
	}
	if _, err := os.Stat(f.client.yieldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Spotify was not allowed to acquire ALSA: %v", err)
	}
	state, _ := f.client.snapshot()
	for key, expected := range map[string]interface{}{
		"source": "spotify", "state": "play", "display_title": "Example song",
		"display_title_top": "First artist, Second artist - Example album",
		"albumart":          "https://example.test/large.jpg", "volume": 65, "duration": float64(210),
	} {
		if state[key] != expected {
			t.Errorf("%s = %#v, want %#v", key, state[key], expected)
		}
	}
	if elapsed := state["elapsed"].(float64); elapsed < 45 || elapsed > 46 {
		t.Errorf("unexpected position: %v", elapsed)
	}
}

func TestSoloistFixedVolume(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	previous := spotify
	spotify = f.client
	t.Cleanup(func() { spotify = previous })
	marker := filepath.Join(filepath.Dir(f.client.yieldPath), "fixed-volume")
	if err := os.WriteFile(marker, []byte("100\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Spotify's slider events must not change the effective output level.
	f.emit(t, map[string]interface{}{"type": "volume_changed", "volume": 20})
	waitSoloist(t, func() bool {
		f.client.mu.Lock()
		defer f.client.mu.Unlock()
		return f.client.volume == 20
	})
	state, selected := f.client.snapshot()
	if !selected || state["volume"] != 100 || state["volume_fixed"] != true {
		t.Fatalf("fixed output not reflected in playback state: %+v", state)
	}
	f.mu.Lock()
	before := len(f.commands)
	f.mu.Unlock()
	response := httptest.NewRecorder()
	mpdProxyHandler(response, httptest.NewRequest(http.MethodGet, "/volume?value=20&source=spotify&mpd_server=localhost:6600", nil))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "amplifier") {
		t.Fatalf("fixed volume request: %d %s", response.Code, response.Body.String())
	}
	f.mu.Lock()
	after := len(f.commands)
	f.mu.Unlock()
	if after != before {
		t.Fatal("fixed volume request reached Soloist")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	state, _ = f.client.snapshot()
	if state["volume"] != 20 || state["volume_fixed"] != false {
		t.Fatalf("software volume did not return after disabling fixed output: %+v", state)
	}
}

func TestSoloistControlsAndErrors(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	previous := spotify
	spotify = f.client
	t.Cleanup(func() { spotify = previous })
	for _, command := range []struct{ path, expected string }{
		{"/next", "skip_next"}, {"/prev", "seek"}, {"/pause", "pause"},
		{"/play", "play"}, {"/volume?value=42&", "set_volume"}, {"/stop", "seek"},
	} {
		path := command.path + "?source=spotify&mpd_server=localhost:6600"
		if strings.Contains(command.path, "?") {
			path = command.path + "source=spotify&mpd_server=localhost:6600"
		}
		response := httptest.NewRecorder()
		mpdProxyHandler(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("%s failed: %d %s", path, response.Code, response.Body.String())
		}
		f.mu.Lock()
		last := f.commands[len(f.commands)-1]
		f.mu.Unlock()
		if last != command.expected {
			t.Fatalf("forwarded %q, want %q", last, command.expected)
		}
	}
	state, selected := f.client.snapshot()
	if !selected || state["state"] != "stop" {
		t.Fatalf("Stop did not stop the selected Spotify source: %+v", state)
	}
	if state["display_title"] != "Example song" || state["albumart"] != "https://example.test/large.jpg" {
		t.Fatalf("Stop cleared Spotify track details: %+v", state)
	}
	if state["elapsed"] != float64(0) {
		t.Fatalf("Stop did not reset the displayed position: %+v", state)
	}
	f.mu.Lock()
	last := len(f.commands) - 1
	if f.commands[last-1] != "pause" || f.commands[last] != "seek" || f.payloads[last]["position_ms"] != float64(0) {
		t.Errorf("Stop did not pause then seek to zero: %v", f.payloads[last-1:])
	}
	f.mu.Unlock()
	if _, err := os.Stat(f.client.yieldPath); err != nil {
		t.Fatalf("Stop did not release ALSA: %v", err)
	}
	f.mu.Lock()
	f.reject = true
	f.mu.Unlock()
	response := httptest.NewRecorder()
	mpdProxyHandler(response, httptest.NewRequest(http.MethodGet, "/next?source=spotify", nil))
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "rejected") {
		t.Fatalf("Soloist rejection was hidden: %d %s", response.Code, response.Body.String())
	}
}

func TestSoloistStopReleasesAudioWhenRewindIsRejected(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	f.mu.Lock()
	f.rejectCommand = "seek"
	f.mu.Unlock()
	err := f.client.control(context.Background(), "stop", nil)
	if err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("rewind rejection was hidden: %v", err)
	}
	if _, err := os.Stat(f.client.yieldPath); err != nil {
		t.Fatalf("failed rewind prevented audio release: %v", err)
	}
	state, selected := f.client.snapshot()
	if !selected || state["state"] != "stop" || state["elapsed"].(float64) < 45 {
		t.Fatalf("failed rewind lost the stopped track or falsely reset its position: %+v", state)
	}
}

func TestSoloistPauseDoesNotRewind(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	if err := f.client.control(context.Background(), "pause", nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, command := range f.commands {
		if command == "seek" {
			t.Fatal("Pause rewound the track")
		}
	}
}

func TestSoloistSeekUsesTrackIdentityAndUpdatesPosition(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	previous := spotify
	spotify = f.client
	t.Cleanup(func() { spotify = previous })
	for _, tc := range []struct {
		position, track string
		code            int
		wantMS          float64
	}{
		{"30.5", "spotify:track:example", 200, 30500},
		{"30.1234", "spotify:track:example", 200, 30123},
		{"999", "spotify:track:example", 200, 210000},
		{"5", "spotify:track:different", 409, 0},
		{"-1", "spotify:track:example", 400, 0},
		{"NaN", "spotify:track:example", 400, 0},
	} {
		f.mu.Lock()
		before := len(f.commands)
		f.mu.Unlock()
		request := httptest.NewRequest("GET", "/seek?source=spotify&position="+tc.position+"&track_id="+tc.track, nil)
		response := httptest.NewRecorder()
		mpdProxyHandler(response, request)
		if response.Code != tc.code {
			t.Fatalf("seek returned HTTP %d: %s", response.Code, response.Body.String())
		}
		f.mu.Lock()
		if tc.code == 200 {
			last := f.payloads[len(f.payloads)-1]
			if len(f.commands) != before+1 || last["command"] != "seek" || last["position_ms"] != tc.wantMS || len(last) != 3 {
				t.Errorf("unexpected seek command: %v", last)
			}
		} else if len(f.commands) != before {
			t.Errorf("rejected seek sent a command: %v", f.commands[before:])
		}
		f.mu.Unlock()
		if tc.code == 200 {
			state, _ := f.client.snapshot()
			elapsed := state["elapsed"].(float64)
			if elapsed < tc.wantMS/1000 || elapsed > tc.wantMS/1000+1 {
				t.Fatalf("seek position not reflected immediately: %v", state)
			}
		}
	}
}

func TestSoloistPreviousThresholdAndImmediateSecondPress(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	for _, tc := range []struct {
		position float64
		want     string
	}{{4999, "skip_prev"}, {5000, "skip_prev"}, {5001, "seek"}, {45000, "seek"}} {
		f.client.mu.Lock()
		f.client.position = soloistPosition{PositionMS: tc.position}
		f.client.mu.Unlock()
		if err := f.client.control(context.Background(), "skip_prev", nil); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		payload := f.payloads[len(f.payloads)-1]
		f.mu.Unlock()
		if payload["command"] != tc.want {
			t.Fatalf("at %.0f ms sent %v, want %s", tc.position, payload, tc.want)
		}
		if tc.want == "seek" && payload["position_ms"] != float64(0) {
			t.Fatalf("restart did not seek to zero: %v", payload)
		}
	}
	// The fake daemon sends no position update in response to seek. The client
	// must still treat a second press as Previous, rather than restarting again.
	if err := f.client.control(context.Background(), "skip_prev", nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.commands[len(f.commands)-1] != "skip_prev" {
		t.Fatalf("second press did not go back: %v", f.commands)
	}
}

func TestSoloistLocalHandoffAndResume(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	if err := f.client.prepareLocal(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, selected := f.client.snapshot(); selected {
		t.Fatal("Spotify still selected after local playback starts")
	}
	if _, err := os.Stat(f.client.yieldPath); err != nil {
		t.Fatal("local playback was not given the ALSA device")
	}
	waitSoloist(t, func() bool { f.client.mu.Lock(); defer f.client.mu.Unlock(); return f.client.status == "paused" })
	f.emit(t, map[string]interface{}{"type": "position_sync", "position": map[string]interface{}{"position_ms": 45000, "speed": 0}})
	if _, selected := f.client.snapshot(); selected {
		t.Fatal("position updates reclaimed local playback")
	}
	f.emit(t, map[string]interface{}{"type": "playback_changed", "status": "buffering"})
	f.emit(t, map[string]interface{}{"type": "playback_changed", "status": "playing"})
	waitSoloist(t, func() bool { _, selected := f.client.snapshot(); return selected })
	if f.stops.Load() != 2 {
		t.Fatalf("Spotify resume did not stop MPD again: %d", f.stops.Load())
	}
}

func TestSoloistExternalResumeAfterStopReleasesYield(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	if err := f.client.control(context.Background(), "stop", nil); err != nil {
		t.Fatal(err)
	}
	waitSoloist(t, func() bool { f.client.mu.Lock(); defer f.client.mu.Unlock(); return f.client.status == "paused" })
	f.emit(t, map[string]interface{}{"type": "playback_changed", "status": "buffering"})
	f.emit(t, map[string]interface{}{"type": "playback_changed", "status": "playing"})
	waitSoloist(t, func() bool {
		_, err := os.Stat(f.client.yieldPath)
		state, selected := f.client.snapshot()
		return errors.Is(err, os.ErrNotExist) && f.stops.Load() == 2 && selected && state["state"] == "play"
	})
	state, selected := f.client.snapshot()
	if !selected || state["state"] != "play" {
		t.Fatalf("Spotify could not resume after Stop: %+v", state)
	}
}

func TestSoloistDoesNotPauseAnotherConnectDevice(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	f.emit(t, map[string]interface{}{"type": "device_changed", "is_active": false})
	waitSoloist(t, func() bool {
		f.client.mu.Lock()
		defer f.client.mu.Unlock()
		return !f.client.deviceActive && !f.client.selected
	})
	f.mu.Lock()
	before := len(f.commands)
	f.mu.Unlock()
	if err := f.client.prepareLocal(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.client.control(context.Background(), "pause", nil); err == nil {
		t.Fatal("a command was sent to an inactive Connect device")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.commands) != before {
		t.Fatal("local playback paused Spotify on another device")
	}
}

func TestSoloistScopeAndNowPlayingWithoutMPD(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	for _, server := range []string{"localhost:6600", "127.0.0.1:6600", "[::1]:6600"} {
		if !f.client.matches(httptest.NewRequest("GET", "/?mpd_server="+server, nil)) {
			t.Errorf("local alias %s not matched", server)
		}
	}
	for _, server := range []string{"other-host:6600", "localhost:6601"} {
		if f.client.matches(httptest.NewRequest("GET", "/?mpd_server="+server, nil)) {
			t.Errorf("unrelated MPD %s was claimed", server)
		}
	}
	previous := spotify
	spotify = f.client
	t.Cleanup(func() { spotify = previous })
	response := httptest.NewRecorder()
	currentSongHandler(response, httptest.NewRequest("GET", "/currentsong", nil))
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"source":"spotify"`) {
		t.Fatalf("Spotify now-playing depended on MPD: %d %s", response.Code, response.Body.String())
	}
}

func TestSoloistPollImmediatelyCorrectsStaleLocalSource(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	previous := spotify
	spotify = f.client
	t.Cleanup(func() { spotify = previous })
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	response := httptest.NewRecorder()
	// The takeover already happened between polls. No further Soloist event
	// should be necessary to replace the browser's stopped-local snapshot.
	pollCurrentSongHandler(response, httptest.NewRequest("GET", "/poll_currentsong?source=mpd&client_id=stale-source-test", nil).WithContext(ctx))
	var state map[string]interface{}
	if err := json.Unmarshal(response.Body.Bytes(), &state); err != nil {
		t.Fatalf("takeover poll did not return promptly: %v; body %q", err, response.Body.String())
	}
	if state["source"] != "spotify" || state["Title"] != "Example song" {
		t.Fatalf("stale takeover snapshot: %+v", state)
	}
}

func TestCurrentSongPrefersTakeoverDuringMPDQuery(t *testing.T) {
	f := newFakeSoloist(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	f.client.mpdHost, f.client.mpdPort, _ = net.SplitHostPort(listener.Addr().String())
	previous := spotify
	spotify = f.client
	t.Cleanup(func() { spotify = previous })
	querying := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = fmt.Fprint(conn, "OK MPD 0.24.0\n")
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			switch scanner.Text() {
			case "currentsong":
				close(querying)
				<-release
				_, _ = fmt.Fprint(conn, "file: Local/old.flac\nTitle: Old local track\n")
			case "status":
				_, _ = fmt.Fprint(conn, "state: stop\nOK\n")
				return
			}
			_, _ = fmt.Fprint(conn, "OK\n")
		}
	}()
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		currentSongHandler(response, httptest.NewRequest("GET", "/currentsong?mpd_server="+listener.Addr().String(), nil))
		close(done)
	}()
	select {
	case <-querying:
	case <-time.After(time.Second):
		t.Fatal("MPD query did not start")
	}
	f.play(t)
	unblock()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("snapshot did not finish")
	}
	var state map[string]interface{}
	if err := json.Unmarshal(response.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	if state["source"] != "spotify" || state["Title"] != "Example song" {
		t.Fatalf("published a stopped local track after takeover: %+v", state)
	}
}

func TestSoloistPollWakesOnTrackChange(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	previous := spotify
	spotify = f.client
	t.Cleanup(func() { spotify = previous })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	response := httptest.NewRecorder()
	done := make(chan struct{})
	before := atomic.LoadInt64(&pollActiveRequests)
	go func() {
		pollCurrentSongHandler(response, httptest.NewRequest("GET", "/poll_currentsong?source=spotify&client_id=soloist-poll-test", nil).WithContext(ctx))
		close(done)
	}()
	waitSoloist(t, func() bool { return atomic.LoadInt64(&pollActiveRequests) > before })
	item := soloistEntity{URI: "spotify:track:next"}
	item.Decorations.Identity.Name = "Next song"
	f.emit(t, map[string]interface{}{"type": "track_changed", "item": item})
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Spotify did not wake the long poll")
	}
	if !strings.Contains(response.Body.String(), "Next song") {
		t.Fatalf("stale now-playing response: %s", response.Body.String())
	}
}

func TestSpotifyTakeoverPreservesMPDQueue(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	commands := make(chan []string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("OK MPD 0.23.0\n"))
		var received []string
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			received = append(received, scanner.Text())
			_, _ = conn.Write([]byte("OK\n"))
		}
		commands <- received
	}()
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	handoff := &mpdAudioHandoff{host: host, port: port, path: filepath.Join(t.TempDir(), "outputs.json")}
	if err := handoff.suspend(); err != nil {
		t.Fatal(err)
	}
	select {
	case received := <-commands:
		if len(received) != 2 || received[0] != "outputs" || received[1] != "stop" {
			t.Fatalf("takeover changed the queue: %v", received)
		}
	case <-time.After(time.Second):
		t.Fatal("MPD takeover connection did not close")
	}
}

func TestMPDIdleWakesOnSourceChangeAndCancellation(t *testing.T) {
	for _, reason := range []string{"spotify", "cancel", "mpd"} {
		t.Run(reason, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			entered := make(chan string, 1)
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = conn.Write([]byte("OK MPD 0.23.0\n"))
				reader := bufio.NewReader(conn)
				line, _ := reader.ReadString('\n')
				entered <- line
				if reason == "mpd" {
					_, _ = conn.Write([]byte("changed: player\nOK\n"))
				}
				_, _ = reader.ReadByte()
			}()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			changed := make(chan struct{})
			done := make(chan error, 1)
			req := httptest.NewRequest("GET", "/poll_currentsong?mpd_server="+listener.Addr().String(), nil).WithContext(ctx)
			go func() { done <- waitForMPDChange(req, changed) }()
			select {
			case line := <-entered:
				if line != "idle playlist player mixer output\n" {
					t.Fatalf("invalid idle protocol: %q", line)
				}
			case <-time.After(time.Second):
				t.Fatal("MPD idle did not start")
			}
			var expected error
			if reason == "spotify" {
				close(changed)
				expected = errPlaybackChanged
			} else if reason == "cancel" {
				cancel()
				expected = context.Canceled
			}
			select {
			case err := <-done:
				if !errors.Is(err, expected) {
					t.Fatalf("idle result %v, want %v", err, expected)
				}
			case <-time.After(time.Second):
				t.Fatal("idle did not wake promptly")
			}
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatal("idle leaked its MPD connection")
			}
		})
	}
}
