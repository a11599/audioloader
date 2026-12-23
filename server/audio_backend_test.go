package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAudioBackendProbe(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pactl"), []byte("#!/bin/sh\nexit \"$PULSE_TEST_EXIT\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	for _, test := range []struct {
		mode, exit  string
		pulse, fail bool
	}{
		{"auto", "0", true, false}, {"auto", "1", false, false},
		{"pulse", "0", true, false}, {"pulse", "1", false, true},
		{"alsa", "0", false, false}, {"invalid", "0", false, true},
	} {
		t.Setenv("AL_AUDIO_BACKEND", test.mode)
		t.Setenv("PULSE_TEST_EXIT", test.exit)
		pulse, err := preferPulse(context.Background())
		if pulse != test.pulse || (err != nil) != test.fail {
			t.Fatalf("mode=%s exit=%s: pulse=%v error=%v", test.mode, test.exit, pulse, err)
		}
	}
}

func TestAudioOutputSelectionAndFallback(t *testing.T) {
	f := newFakeMPDAudio(t, []mpdAudioOutput{
		{ID: 0, Name: "DAC", Plugin: "alsa", Enabled: true},
		{ID: 1, Name: "Disabled DAC", Plugin: "alsa"},
		{ID: 2, Name: "Shared audio", Plugin: "pulse"},
		{ID: 3, Name: "Stream", Plugin: "httpd", Enabled: true},
	})
	path := filepath.Join(t.TempDir(), "outputs.json")
	selectMode := func(pulse bool) error {
		return withMPDAudio(f.host, f.port, func(w *mpdAudioConnection) error {
			return selectAudioOutputs(w, pulse, path, "localhost:6600")
		})
	}
	for i := 0; i < 2; i++ {
		if err := selectMode(true); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		if f.outputs[0].Enabled || f.outputs[1].Enabled || !f.outputs[2].Enabled || !f.outputs[3].Enabled {
			t.Fatalf("wrong Pulse selection: %+v", f.outputs)
		}
		f.mu.Unlock()
	}
	// IDs can change after an MPD restart; names remain the recovery key.
	f.mu.Lock()
	f.outputs[0].ID, f.outputs[2].ID = 10, 12
	f.mu.Unlock()
	if err := selectMode(false); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.outputs[0].Enabled || f.outputs[1].Enabled || f.outputs[2].Enabled || !f.outputs[3].Enabled {
		t.Fatalf("wrong ALSA fallback: %+v", f.outputs)
	}
	for _, cmd := range f.commands {
		if cmd != "outputs" && !strings.HasPrefix(cmd, "enableoutput ") && !strings.HasPrefix(cmd, "disableoutput ") {
			t.Fatalf("selection changed playback/queue: %s", cmd)
		}
	}
}

func TestAudioOutputSelectionRecoversPartialFailure(t *testing.T) {
	f := newFakeMPDAudio(t, []mpdAudioOutput{
		{ID: 0, Name: "DAC", Plugin: "alsa", Enabled: true},
		{ID: 1, Name: "Shared audio", Plugin: "pulse"},
	})
	path := filepath.Join(t.TempDir(), "outputs.json")
	f.reject = "enableoutput 1"
	err := withMPDAudio(f.host, f.port, func(w *mpdAudioConnection) error {
		return selectAudioOutputs(w, true, path, "localhost:6600")
	})
	if err == nil {
		t.Fatal("output failure was ignored")
	}
	err = withMPDAudio(f.host, f.port, func(w *mpdAudioConnection) error {
		return selectAudioOutputs(w, false, path, "localhost:6600")
	})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.outputs[0].Enabled || f.outputs[1].Enabled {
		t.Fatal("original ALSA output not restored after partial setup")
	}
}

func TestAudioOutputSelectionPreservesManualSilence(t *testing.T) {
	f := newFakeMPDAudio(t, []mpdAudioOutput{
		{ID: 0, Name: "DAC", Plugin: "alsa", Enabled: true},
		{ID: 1, Name: "Shared audio", Plugin: "pulse"},
	})
	path := filepath.Join(t.TempDir(), "outputs.json")
	selectMode := func(pulse bool) {
		t.Helper()
		if err := withMPDAudio(f.host, f.port, func(w *mpdAudioConnection) error {
			return selectAudioOutputs(w, pulse, path, "localhost:6600")
		}); err != nil {
			t.Fatal(err)
		}
	}
	selectMode(true)
	f.mu.Lock()
	f.outputs[1].Enabled = false // User explicitly disables their audio output.
	outputs := append([]mpdAudioOutput(nil), f.outputs...)
	f.mu.Unlock()
	if err := rememberAudioOutputChoice(path, "localhost:6600", outputs); err != nil {
		t.Fatal(err)
	}
	selectMode(false)
	selectMode(true)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.outputs[0].Enabled || f.outputs[1].Enabled {
		t.Fatal("backend selection overrode explicitly disabled outputs")
	}
}

func TestAudioOutputSelectionRestoresPulseAfterMPDRestart(t *testing.T) {
	f := newFakeMPDAudio(t, []mpdAudioOutput{
		{ID: 0, Name: "DAC", Plugin: "alsa", Enabled: true},
		{ID: 1, Name: "Shared audio", Plugin: "pulse"},
	})
	path := filepath.Join(t.TempDir(), "outputs.json")
	selectMode := func(pulse bool) {
		t.Helper()
		if err := withMPDAudio(f.host, f.port, func(w *mpdAudioConnection) error {
			return selectAudioOutputs(w, pulse, path, "localhost:6600")
		}); err != nil {
			t.Fatal(err)
		}
	}
	selectMode(true)
	f.mu.Lock()
	f.outputs[1].Enabled = false // MPD's configured startup default, not a UI action.
	f.mu.Unlock()
	selectMode(true)
	f.mu.Lock()
	if !f.outputs[1].Enabled || f.outputs[0].Enabled {
		t.Fatal("MPD restart left the shared output disabled")
	}
	f.mu.Unlock()
	selectMode(false)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.outputs[0].Enabled || f.outputs[1].Enabled {
		t.Fatal("MPD restart erased the original ALSA fallback choice")
	}
}

func TestPulseHandoffDoesNotWaitForALSA(t *testing.T) {
	directory := t.TempDir()
	s := newSoloistClient("", filepath.Join(directory, "alsa.yield"), "", "localhost", "6600")
	if err := os.WriteFile(filepath.Join(directory, "audio-backend"), []byte("pulse\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s.waitRelease = func(context.Context) error { t.Fatal("Pulse handoff waited for ALSA"); return nil }
	if err := s.yieldAudio(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.restoreLocal(); err != nil {
		t.Fatalf("Pulse handoff tried to restore a direct ALSA reservation: %v", err)
	}
	if _, err := os.Stat(s.yieldPath); !os.IsNotExist(err) {
		t.Fatalf("Pulse handoff created hardware yield file: %v", err)
	}
}
