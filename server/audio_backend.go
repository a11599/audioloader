package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Both the app and Soloist launcher use this preference. Probe an actual server,
// not the presence of its socket or client library (which may be stale).
func preferPulse(ctx context.Context) (bool, error) {
	mode := getEnv("AL_AUDIO_BACKEND", "auto")
	switch mode {
	case "alsa":
		return false, nil
	case "", "auto", "pulse":
	default:
		return false, fmt.Errorf("invalid AL_AUDIO_BACKEND %q: choose auto, pulse or alsa", mode)
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := exec.CommandContext(probe, "pactl", "info").Run()
	if err != nil && mode == "pulse" {
		return false, fmt.Errorf("PulseAudio server unavailable: %w", err)
	}
	return err == nil, nil
}

type audioOutputSelection struct {
	Server   string   `json:"server"`
	ALSA     []string `json:"alsa"`
	Pulse    []string `json:"pulse"` // Only outputs enabled by automatic selection.
	Ready    bool     `json:"ready"`
	Disabled bool     `json:"disabled,omitempty"` // Explicit UI choice, never inferred at boot.
}

var audioSelectionMu sync.Mutex

// Select transport without touching MPD's queue/player. Remember original ALSA
// choices so restarting without a Pulse server can restore direct output.
func selectAudioOutputs(w *mpdAudioConnection, pulse bool, path, server string) error {
	audioSelectionMu.Lock()
	defer audioSelectionMu.Unlock()
	state := audioOutputSelection{Server: server}
	data, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(data, &state); err != nil {
			return err
		}
		if state.Server != server {
			return errors.New("saved audio selection belongs to a different MPD server")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	outputs, err := w.outputs()
	if err != nil {
		return err
	}
	if state.Disabled {
		for _, output := range outputs {
			if output.Enabled && (output.Plugin == "alsa" || output.Plugin == "pulse") {
				if _, err := w.command(fmt.Sprintf("disableoutput %d", output.ID)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if pulse {
		var selected *mpdAudioOutput
		for i := range outputs {
			if outputs[i].Plugin == "pulse" {
				if selected == nil || outputs[i].Enabled {
					selected = &outputs[i]
				}
				if outputs[i].Enabled {
					break
				}
			}
		}
		if selected == nil {
			return errors.New("PulseAudio is available but MPD has no pulse audio_output; keeping existing outputs")
		}
		for _, output := range outputs {
			if output.Plugin == "alsa" && output.Enabled && !containsOutput(state.ALSA, output.Name) {
				state.ALSA = append(state.ALSA, output.Name)
			}
		}
		if !selected.Enabled && !containsOutput(state.Pulse, selected.Name) {
			// With every local output disabled, preserve the user's silent state.
			if len(state.ALSA) == 0 {
				return nil
			}
			state.Pulse = append(state.Pulse, selected.Name)
		}
		state.Ready = false
		if err := saveAudioSelection(path, state); err != nil {
			return err
		}
		for _, output := range outputs {
			if output.Plugin == "alsa" && output.Enabled {
				if _, err := w.command(fmt.Sprintf("disableoutput %d", output.ID)); err != nil {
					return err
				}
			}
		}
		if !selected.Enabled {
			_, err = w.command(fmt.Sprintf("enableoutput %d", selected.ID))
		}
		if err != nil {
			return err
		}
		state.Ready = true
		return saveAudioSelection(path, state)
	}
	// Restore only what this selector changed; leave unrelated outputs alone.
	for _, output := range outputs {
		if output.Plugin == "pulse" && output.Enabled && containsOutput(state.Pulse, output.Name) {
			if _, err := w.command(fmt.Sprintf("disableoutput %d", output.ID)); err != nil {
				return err
			}
		}
	}
	for _, output := range outputs {
		if output.Plugin == "alsa" && !output.Enabled && containsOutput(state.ALSA, output.Name) {
			if _, err := w.command(fmt.Sprintf("enableoutput %d", output.ID)); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// MPD's startup configuration/state restoration can disable an output without a
// user action. Record all-off only after an explicit UI toggle; keep fallback
// choices intact so an MPD restart cannot erase the original ALSA selection.
func rememberAudioOutputChoice(path, server string, outputs []mpdAudioOutput) error {
	audioSelectionMu.Lock()
	defer audioSelectionMu.Unlock()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var state audioOutputSelection
	if err := json.Unmarshal(data, &state); err != nil {
		return err
	}
	if state.Server != server {
		return errors.New("saved audio selection belongs to a different MPD server")
	}
	state.Disabled = true
	for _, output := range outputs {
		if output.Enabled && (output.Plugin == "alsa" || output.Plugin == "pulse") {
			state.Disabled = false
		}
	}
	return saveAudioSelection(path, state)
}

func containsOutput(names []string, name string) bool {
	for _, candidate := range names {
		if candidate == name {
			return true
		}
	}
	return false
}

func saveAudioSelection(path string, state audioOutputSelection) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".audio-output-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(state)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func configureAudioBackend(ctx context.Context) error {
	if !isLoopbackHost(mpdHost) {
		return nil // A local Pulse probe says nothing about a remote MPD host.
	}
	pulse, err := preferPulse(ctx)
	if err != nil {
		return err
	}
	server := (&mpdAudioHandoff{host: mpdHost, port: mpdPort}).server()
	return withMPDAudio(mpdHost, mpdPort, func(w *mpdAudioConnection) error {
		return selectAudioOutputs(w, pulse, filepath.Join(clientDB, "audio-output-selection.json"), server)
	})
}

// Published by the launcher, not inferred from a live Pulse server: Soloist may
// have deliberately started with the direct ALSA fallback.
func (s *soloistClient) usesPulse() bool {
	data, err := os.ReadFile(filepath.Join(filepath.Dir(s.yieldPath), "audio-backend"))
	return err == nil && strings.TrimSpace(string(data)) == "pulse"
}
