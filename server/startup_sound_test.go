package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type startupFakePartition struct {
	state, song, elapsed string
	queue                []string
	options              map[string]string
	polls                int
}

type startupFakeMPD struct {
	mu                sync.Mutex
	host, port        string
	partitions        map[string]*startupFakePartition
	owners            []string
	enabled           []bool
	commands          []string
	fetched           []byte
	hold, failCleanup bool
	reject            string
	playing           chan struct{}
	playOnce          sync.Once
}

func newStartupFakeMPD(t *testing.T) *startupFakeMPD {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	f := &startupFakeMPD{host: host, port: port, playing: make(chan struct{}),
		owners: []string{"default", "default", "default"}, enabled: []bool{true, false, true},
		partitions: map[string]*startupFakePartition{"default": {
			state: "pause", song: "73", elapsed: "42.5", queue: []string{"Artist/Album/first.flac", "Artist/Album/second.flac"},
			options: map[string]string{"repeat": "1", "random": "1", "single": "oneshot", "consume": "1", "xfade": "7", "volume": "65"},
		}},
	}
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			workers.Add(1)
			go func() { defer workers.Done(); f.serve(conn) }()
		}
	}()
	t.Cleanup(func() { listener.Close(); workers.Wait() })
	return f
}

func (f *startupFakeMPD) serve(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(conn, "OK MPD 0.24.0\n")
	partition := "default"
	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		line := scanner.Text()
		command, arg, _ := strings.Cut(line, " ")
		quoted, _ := strconv.Unquote(arg)
		f.mu.Lock()
		f.commands = append(f.commands, partition+": "+line)
		if f.reject == command && partition != "default" || f.reject == "newpartition" && command == "newpartition" {
			f.reject = "" // Reject just once, allowing cleanup to recover partial setup.
			f.mu.Unlock()
			fmt.Fprint(conn, "ACK [5@0] {} fixture rejection\n")
			continue
		}
		p := f.partitions[partition]
		err := ""
		switch command {
		case "status":
			if partition != "default" && p.state == "play" && !f.hold {
				p.polls++
				if p.polls >= 2 {
					p.state = "stop"
				}
			}
			fmt.Fprintf(conn, "state: %s\nsongid: %s\nelapsed: %s\n", p.state, p.song, p.elapsed)
			for key, value := range p.options {
				fmt.Fprintf(conn, "%s: %s\n", key, value)
			}
		case "outputs":
			for id, name := range []string{"Main output", "Disabled output", "Stream output"} {
				enabled := 0
				if f.owners[id] == partition && f.enabled[id] {
					enabled = 1
				}
				fmt.Fprintf(conn, "outputid: %d\noutputname: %s\nplugin: alsa\noutputenabled: %d\n", id, name, enabled)
			}
		case "listpartitions":
			for name := range f.partitions {
				fmt.Fprintf(conn, "partition: %s\n", name)
			}
		case "newpartition":
			f.partitions[quoted] = &startupFakePartition{state: "stop", options: make(map[string]string)}
		case "partition":
			if f.partitions[quoted] == nil {
				err = "missing partition"
			} else {
				partition = quoted
			}
		case "moveoutput":
			id := -1
			for n, name := range []string{"Main output", "Disabled output", "Stream output"} {
				if name == quoted {
					id = n
				}
			}
			if id < 0 || f.failCleanup && partition == "default" || id >= 0 && f.owners[id] == partition {
				err = "cannot move output"
			} else {
				f.owners[id], f.enabled[id] = partition, false
			}
		case "enableoutput":
			id, _ := strconv.Atoi(arg)
			f.owners[id], f.enabled[id] = partition, true
		case "repeat", "random", "consume", "single", "crossfade", "setvol":
			key := command
			if key == "crossfade" {
				key = "xfade"
			} else if key == "setvol" {
				key = "volume"
			}
			p.options[key] = arg
		case "addid":
			p.queue = append(p.queue, quoted)
			response, fetchErr := http.Get(quoted)
			if fetchErr != nil {
				err = fetchErr.Error()
			} else {
				f.fetched, _ = io.ReadAll(response.Body)
				response.Body.Close()
				if response.StatusCode != 200 {
					err = "cannot read startup sound"
				}
			}
			fmt.Fprint(conn, "Id: 99\n")
		case "play":
			p.state = "play"
			f.playOnce.Do(func() { close(f.playing) })
		case "stop":
			p.state = "stop"
		case "delpartition":
			delete(f.partitions, quoted)
		default:
			err = "unexpected command " + command
		}
		f.mu.Unlock()
		if err != "" {
			fmt.Fprintf(conn, "ACK [5@0] {} %s\n", err)
		} else {
			fmt.Fprint(conn, "OK\n")
		}
	}
}

func startupFixture(t *testing.T, f *startupFakeMPD) *startupSoundPlayer {
	t.Helper()
	db := t.TempDir()
	file := filepath.Join(db, "startup sound.wav")
	if err := os.WriteFile(file, []byte("RIFF startup audio fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	s := newStartupSoundPlayer(context.Background(), file, f.host, f.port, db)
	s.bootID = func() (string, error) { return "boot-one", nil }
	s.busy = func() bool { return false }
	s.pollInterval = time.Millisecond
	s.readyTimeout, s.playTimeout = time.Second, time.Second
	t.Cleanup(s.cancel)
	return s
}

func waitStartup(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("startup sound did not finish")
	}
}

func checkStartupPreserved(t *testing.T, f *startupFakeMPD) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	want := &startupFakePartition{state: "pause", song: "73", elapsed: "42.5",
		queue:   []string{"Artist/Album/first.flac", "Artist/Album/second.flac"},
		options: map[string]string{"repeat": "1", "random": "1", "single": "oneshot", "consume": "1", "xfade": "7", "volume": "65"}}
	if !reflect.DeepEqual(f.partitions["default"], want) {
		t.Fatalf("normal playback state changed: %+v", f.partitions["default"])
	}
	if len(f.partitions) != 1 || !reflect.DeepEqual(f.owners, []string{"default", "default", "default"}) || !reflect.DeepEqual(f.enabled, []bool{true, false, true}) {
		t.Fatalf("startup partition or borrowed outputs remain: partitions=%v owners=%v enabled=%v", f.partitions, f.owners, f.enabled)
	}
}

func TestStartupSoundPreservesQueueAndPlaysOncePerBoot(t *testing.T) {
	f := newStartupFakeMPD(t)
	s := startupFixture(t, f)
	s.run()
	checkStartupPreserved(t, f)
	f.mu.Lock()
	if string(f.fetched) != "RIFF startup audio fixture" {
		t.Fatalf("MPD did not receive configured file: %q", f.fetched)
	}
	firstCommands := len(f.commands)
	f.mu.Unlock()
	restart := newStartupSoundPlayer(context.Background(), s.file, s.host, s.port, filepath.Dir(s.recordPath))
	restart.bootID, restart.busy = s.bootID, s.busy
	restart.run()
	f.mu.Lock()
	if len(f.commands) != firstCommands {
		t.Error("app restart contacted MPD or replayed the cue in the same boot")
	}
	f.mu.Unlock()
	reboot := newStartupSoundPlayer(context.Background(), s.file, s.host, s.port, filepath.Dir(s.recordPath))
	reboot.bootID = func() (string, error) { return "boot-two", nil }
	reboot.busy, reboot.pollInterval = s.busy, time.Millisecond
	reboot.run()
	checkStartupPreserved(t, f)
}

func TestStartupSoundDisabledAndActivePlayback(t *testing.T) {
	for _, kind := range []string{"disabled", "mpd", "spotify"} {
		t.Run(kind, func(t *testing.T) {
			f := newStartupFakeMPD(t)
			s := startupFixture(t, f)
			if kind == "disabled" {
				s.file = ""
			} else if kind == "mpd" {
				f.partitions["default"].state = "play"
			} else {
				s.busy = func() bool { return true }
			}
			s.run()
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, command := range f.commands {
				if strings.Contains(command, "newpartition") || strings.Contains(command, "moveoutput") {
					t.Fatalf("startup interrupted existing playback: %v", f.commands)
				}
			}
			if kind == "disabled" && len(f.commands) != 0 {
				t.Fatal("disabled startup sound contacted MPD")
			}
		})
	}
}

func TestStartupSoundSetupFailuresAndTimeoutRestoreOutputs(t *testing.T) {
	for _, failure := range []string{"newpartition", "moveoutput", "addid", "play", "timeout", "missing-file"} {
		t.Run(failure, func(t *testing.T) {
			f := newStartupFakeMPD(t)
			s := startupFixture(t, f)
			if failure == "timeout" {
				f.hold = true
				s.playTimeout = 10 * time.Millisecond
			} else if failure == "missing-file" {
				s.file += ".missing"
			} else {
				f.reject = failure
			}
			s.run()
			checkStartupPreserved(t, f)
		})
	}
}

func TestStartupSoundUserAndSpotifyTakeover(t *testing.T) {
	for _, source := range []string{"user", "spotify", "other-mpd-client"} {
		t.Run(source, func(t *testing.T) {
			f := newStartupFakeMPD(t)
			f.hold = true
			s := startupFixture(t, f)
			var busy atomic.Bool
			s.busy = busy.Load
			go s.run()
			waitStartup(t, f.playing)
			if source == "user" {
				previous := startupCue
				startupCue = s
				t.Cleanup(func() { startupCue = previous })
				query := url.Values{"mpd_server": {net.JoinHostPort(s.host, s.port)}}
				if err := interruptStartupSoundRequest(httptest.NewRequest("GET", "/play?"+query.Encode(), nil)); err != nil {
					t.Fatal(err)
				}
			} else if source == "spotify" {
				busy.Store(true)
			} else {
				f.mu.Lock()
				f.partitions["default"].state = "play"
				f.mu.Unlock()
			}
			waitStartup(t, s.done)
			if source == "other-mpd-client" {
				f.mu.Lock()
				if f.partitions["default"].state != "play" {
					t.Error("startup cleanup stopped the user's playback")
				}
				f.partitions["default"].state = "pause"
				f.mu.Unlock()
			}
			checkStartupPreserved(t, f)
		})
	}
}

func TestStartupSoundRecoveryWorksWhenDisabled(t *testing.T) {
	f := newStartupFakeMPD(t)
	s := startupFixture(t, f)
	f.failCleanup = true
	s.run()
	if s.cleanupErr == nil {
		t.Fatal("failed cleanup was not reported")
	}
	data, err := os.ReadFile(s.recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var record startupSoundRecord
	if err := json.Unmarshal(data, &record); err != nil || record.Complete || record.Partition == "" {
		t.Fatalf("recovery record was lost: %s (%v)", data, err)
	}
	f.mu.Lock()
	f.failCleanup = false
	f.mu.Unlock()
	recovery := newStartupSoundPlayer(context.Background(), "", s.host, s.port, filepath.Dir(s.recordPath))
	recovery.bootID = s.bootID
	recovery.cancel() // An early user action must not prevent output recovery.
	recovery.run()
	checkStartupPreserved(t, f)
}

func TestStartupSoundFileServing(t *testing.T) {
	file := filepath.Join(t.TempDir(), "startup.wav")
	if err := os.WriteFile(file, []byte("0123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	uri, closeServer, err := serveStartupSound(file)
	if err != nil {
		t.Fatal(err)
	}
	defer closeServer()
	for _, test := range []struct {
		method, suffix, byteRange, want string
		status                          int
	}{
		{"GET", "", "", "0123456789", http.StatusOK},
		{"HEAD", "", "", "", http.StatusOK},
		{"GET", "", "bytes=2-5", "2345", http.StatusPartialContent},
		{"GET", "", "bytes=6-9", "6789", http.StatusPartialContent},
		{"GET", "/another-file", "", "404 page not found\n", http.StatusNotFound},
	} {
		req, err := http.NewRequest(test.method, uri+test.suffix, nil)
		if err != nil {
			t.Fatal(err)
		}
		if test.byteRange != "" {
			req.Header.Set("Range", test.byteRange)
		}
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != test.status || string(body) != test.want {
			t.Fatalf("%s %s: status=%d body=%q error=%v", test.method, test.byteRange, response.StatusCode, body, err)
		}
	}
}

func TestStartupSoundPathExpansion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SOUND_DIR", filepath.Join(home, "sounds"))
	for _, test := range []struct{ value, want string }{
		{"", ""}, {"   ", ""}, {"~/sounds/startup.wav", filepath.Join(home, "sounds", "startup.wav")},
		{"$HOME/sounds/startup.wav", filepath.Join(home, "sounds", "startup.wav")},
		{"${SOUND_DIR}/startup.wav", filepath.Join(home, "sounds", "startup.wav")},
	} {
		t.Setenv("AL_STARTUP_SOUND", test.value)
		if got := configuredStartupSound(); got != test.want {
			t.Errorf("path %q became %q, want %q", test.value, got, test.want)
		}
	}
}
