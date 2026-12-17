package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type fakeMPDAudio struct {
	host, port string
	mu         sync.Mutex
	outputs    []mpdAudioOutput
	commands   []string
	reject     string
}

func newFakeMPDAudio(t *testing.T, outputs []mpdAudioOutput) *fakeMPDAudio {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	f := &fakeMPDAudio{host: host, port: port, outputs: outputs}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	return f
}

func (f *fakeMPDAudio) serve(conn net.Conn) {
	defer conn.Close()
	_, _ = fmt.Fprint(conn, "OK MPD 0.24.0\n")
	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		command := scanner.Text()
		f.mu.Lock()
		f.commands = append(f.commands, command)
		if command == f.reject {
			_, _ = fmt.Fprint(conn, "ACK [5@0] {} fixture rejected command\n")
		} else if command == "outputs" {
			for _, output := range f.outputs {
				enabled := 0
				if output.Enabled {
					enabled = 1
				}
				_, _ = fmt.Fprintf(conn, "outputid: %d\noutputname: %s\nplugin: %s\noutputenabled: %d\nattribute: dop=0\n", output.ID, output.Name, output.Plugin, enabled)
			}
			_, _ = fmt.Fprint(conn, "OK\n")
		} else {
			parts := strings.Fields(command)
			if len(parts) == 2 && (parts[0] == "disableoutput" || parts[0] == "enableoutput") {
				id, _ := strconv.Atoi(parts[1])
				for i := range f.outputs {
					if f.outputs[i].ID == id {
						f.outputs[i].Enabled = parts[0] == "enableoutput"
					}
				}
			}
			_, _ = fmt.Fprint(conn, "OK\n")
		}
		f.mu.Unlock()
	}
}

func (f *fakeMPDAudio) handoff(t *testing.T) *mpdAudioHandoff {
	return &mpdAudioHandoff{host: f.host, port: f.port, path: filepath.Join(t.TempDir(), "mpd-outputs.json")}
}

func TestMPDAudioHandoffPreservesOutputChoicesAndQueue(t *testing.T) {
	f := newFakeMPDAudio(t, []mpdAudioOutput{
		{ID: 0, Name: "AudioCard", Plugin: "alsa", Enabled: true},
		{ID: 1, Name: "Disabled DAC", Plugin: "alsa", Enabled: false},
		{ID: 2, Name: "Stream", Plugin: "httpd", Enabled: true},
	})
	h := f.handoff(t)
	if err := h.suspend(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if f.outputs[0].Enabled || f.outputs[1].Enabled || !f.outputs[2].Enabled {
		t.Errorf("unexpected output state during Spotify: %+v", f.outputs)
	}
	if strings.Join(f.commands, ",") != "outputs,stop,disableoutput 0" {
		t.Errorf("takeover changed more than playback/output ownership: %v", f.commands)
	}
	f.mu.Unlock()
	if err := h.suspend(); err != nil { // Retry must not forget the original enabled state.
		t.Fatal(err)
	}
	if err := h.restore(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if !f.outputs[0].Enabled || f.outputs[1].Enabled || !f.outputs[2].Enabled {
		t.Errorf("output choices were not restored: %+v", f.outputs)
	}
	f.mu.Unlock()
	if _, err := os.Stat(h.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restoration did not clear its saved state: %v", err)
	}
}

func TestMPDAudioRestoreAfterAppRestartAndOutputRenumbering(t *testing.T) {
	f := newFakeMPDAudio(t, []mpdAudioOutput{{ID: 0, Name: "AudioCard", Plugin: "alsa", Enabled: true}})
	h := f.handoff(t)
	if err := h.suspend(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.outputs[0].ID = 7
	f.mu.Unlock()
	restarted := &mpdAudioHandoff{host: "localhost", port: f.port, path: h.path}
	if err := restarted.restore(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.outputs[0].Enabled || f.commands[len(f.commands)-1] != "enableoutput 7" {
		t.Fatalf("restoration used stale IDs: %v %+v", f.commands, f.outputs)
	}
}

func TestMPDAudioHandoffRecoversPartialFailure(t *testing.T) {
	f := newFakeMPDAudio(t, []mpdAudioOutput{
		{ID: 0, Name: "AudioCard", Plugin: "alsa", Enabled: true},
		{ID: 1, Name: "Other DAC", Plugin: "alsa", Enabled: true},
	})
	h := f.handoff(t)
	f.reject = "disableoutput 1"
	if err := h.suspend(); err == nil {
		t.Fatal("expected disable failure")
	}
	f.mu.Lock()
	f.reject = ""
	f.mu.Unlock()
	if err := h.suspend(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.reject = "enableoutput 1"
	f.mu.Unlock()
	if err := h.restore(); err == nil {
		t.Fatal("expected restore failure")
	}
	if _, err := os.Stat(h.path); err != nil {
		t.Fatal("failed restoration discarded its recovery state")
	}
	f.mu.Lock()
	f.reject = ""
	f.mu.Unlock()
	if err := h.restore(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.outputs[0].Enabled || !f.outputs[1].Enabled {
		t.Fatal("partial restoration was not recovered")
	}
}

func TestMPDAudioHandoffRejectsSavedStateFromAnotherServer(t *testing.T) {
	f := newFakeMPDAudio(t, []mpdAudioOutput{{ID: 0, Name: "DAC", Plugin: "alsa", Enabled: true}})
	h := f.handoff(t)
	if err := os.WriteFile(h.path, []byte(`{"server":"other-host:6600","outputs":["DAC"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := h.restore(); err == nil {
		t.Fatal("restored output state from a different MPD server")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.commands) != 0 {
		t.Fatalf("contacted the wrong MPD server: %v", f.commands)
	}
}

func TestSoloistRestoresOutputsAfterALSARelease(t *testing.T) {
	f := newFakeSoloist(t)
	f.play(t)
	released := false
	restored := false
	f.client.waitRelease = func(context.Context) error { released = true; return nil }
	f.client.restoreLocal = func() error {
		if !released {
			t.Error("MPD was enabled before Spotify released ALSA")
		}
		restored = true
		return nil
	}
	if err := f.client.prepareLocal(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !restored {
		t.Fatal("local playback did not restore MPD outputs")
	}
}
