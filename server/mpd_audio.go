package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type mpdAudioOutput struct {
	ID      int
	Name    string
	Plugin  string
	Enabled bool
}

type mpdOutputReservation struct {
	Server  string   `json:"server"`
	Outputs []string `json:"outputs"`
}

// Persist names, not IDs: MPD may renumber outputs after restarting. The record
// is saved before disabling anything so an interrupted takeover is recoverable.
type mpdAudioHandoff struct {
	host, port, path string
}

func (h *mpdAudioHandoff) server() string {
	host := h.host
	if isLoopbackHost(host) {
		host = "localhost"
	}
	return net.JoinHostPort(host, h.port)
}

func (h *mpdAudioHandoff) load() (mpdOutputReservation, error) {
	state := mpdOutputReservation{Server: h.server()}
	data, err := os.ReadFile(h.path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, fmt.Errorf("read MPD output handoff: %w", err)
	}
	if state.Server != h.server() {
		return state, fmt.Errorf("saved MPD output handoff belongs to %s, not %s", state.Server, h.server())
	}
	return state, nil
}

func (h *mpdAudioHandoff) save(state mpdOutputReservation) error {
	if err := os.MkdirAll(filepath.Dir(h.path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(h.path), ".mpd-outputs-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := json.NewEncoder(f).Encode(state); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), h.path)
}

// MPD stop alone does not close an ALSA output with always_on=yes and
// close_on_pause=no. Disable enabled ALSA outputs for Spotify, preserving both
// the queue and outputs (HTTP, FIFO, etc.) that do not directly own the DAC.
func (h *mpdAudioHandoff) suspend() error {
	state, err := h.load()
	if err != nil {
		return err
	}
	return withMPDAudio(h.host, h.port, func(w *mpdAudioConnection) error {
		outputs, err := w.outputs()
		if err != nil {
			return err
		}
		remembered := make(map[string]bool)
		for _, name := range state.Outputs {
			remembered[name] = true
		}
		for _, output := range outputs {
			if output.Plugin == "alsa" && output.Enabled && !remembered[output.Name] {
				state.Outputs = append(state.Outputs, output.Name)
				remembered[output.Name] = true
			}
		}
		if len(state.Outputs) > 0 {
			if err := h.save(state); err != nil {
				return err
			}
		}
		if _, err := w.command("stop"); err != nil {
			return err
		}
		for _, output := range outputs {
			if output.Plugin == "alsa" && output.Enabled {
				if _, err := w.command(fmt.Sprintf("disableoutput %d", output.ID)); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (h *mpdAudioHandoff) restore() error {
	state, err := h.load()
	if err != nil || len(state.Outputs) == 0 {
		return err
	}
	err = withMPDAudio(h.host, h.port, func(w *mpdAudioConnection) error {
		outputs, err := w.outputs()
		if err != nil {
			return err
		}
		remembered := make(map[string]bool)
		for _, name := range state.Outputs {
			remembered[name] = true
		}
		for _, output := range outputs {
			if output.Plugin == "alsa" && remembered[output.Name] && !output.Enabled {
				if _, err := w.command(fmt.Sprintf("enableoutput %d", output.ID)); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err // Keep the reservation so restoration can be retried.
	}
	err = os.Remove(h.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Dedicated bounded connections avoid the general proxy's long retry budget.
// Use net.Conn directly; MPD's client type cannot safely close concurrent Idle.
type mpdAudioConnection struct {
	conn net.Conn
	text *textproto.Conn
}

func withMPDAudio(host, port string, action func(*mpdAudioConnection) error) error {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 2*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	w := &mpdAudioConnection{conn: conn, text: textproto.NewConn(conn)}
	greeting, err := w.text.ReadLine()
	if err != nil || !strings.HasPrefix(greeting, "OK MPD ") {
		return fmt.Errorf("MPD greeting: %q: %v", greeting, err)
	}
	return action(w)
}

func (w *mpdAudioConnection) command(command string) ([]string, error) {
	if _, err := fmt.Fprintf(w.conn, "%s\n", command); err != nil {
		return nil, err
	}
	var rows []string
	for {
		line, err := w.text.ReadLine()
		if err != nil {
			return nil, err
		}
		if line == "OK" {
			return rows, nil
		}
		if strings.HasPrefix(line, "ACK") {
			return nil, fmt.Errorf("MPD %s: %s", command, line)
		}
		rows = append(rows, line)
	}
}

func (w *mpdAudioConnection) outputs() ([]mpdAudioOutput, error) {
	rows, err := w.command("outputs")
	if err != nil {
		return nil, err
	}
	var outputs []mpdAudioOutput
	for _, line := range rows {
		key, value, found := strings.Cut(line, ": ")
		if !found {
			continue
		}
		if key == "outputid" {
			id, err := strconv.Atoi(value)
			if err != nil || id < 0 {
				return nil, fmt.Errorf("invalid MPD output ID %q", value)
			}
			outputs = append(outputs, mpdAudioOutput{ID: id})
		} else if len(outputs) > 0 {
			output := &outputs[len(outputs)-1]
			switch key {
			case "outputname":
				output.Name = value
			case "plugin":
				output.Plugin = value
			case "outputenabled":
				output.Enabled = value == "1"
			}
		}
	}
	return outputs, nil
}
