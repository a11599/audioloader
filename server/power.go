package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

func runPowerCommand(ctx context.Context, name string, args ...string) error {
	output, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		log.Error().Err(err).Str("output", strings.TrimSpace(string(output))).Msg("Host power action failed")
	}
	return err
}

func preparePowerPlayback(ctx context.Context) error {
	if err := interruptStartupSound(ctx); err != nil {
		return err
	}
	if active, err := spotify.pauseForPower(ctx); active || err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return withMPDAudio(mpdHost, mpdPort, pauseMPDForPower)
}

func pauseMPDForPower(w *mpdAudioConnection) error {
	status, err := w.command("status")
	if err != nil {
		return err
	}
	playing := false
	for _, row := range status {
		if row == "state: play" {
			playing = true
		}
	}
	if !playing {
		return nil
	}
	song, err := w.command("currentsong")
	if err != nil {
		return err
	}
	command := "pause 1"
	for _, row := range song {
		if file, ok := strings.CutPrefix(row, "file: "); ok {
			uri, err := url.Parse(file)
			if err == nil && (uri.Scheme == "http" || uri.Scheme == "https") {
				command = "stop" // A live radio stream cannot meaningfully pause.
			}
		}
	}
	_, err = w.command(command)
	return err
}

func newPowerHandler(run func(context.Context, string, ...string) error, prepare func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "Use POST for power actions", http.StatusMethodNotAllowed)
			return
		}
		// Other APIs permit cross-origin frontend development. Host power actions
		// must not be callable by an unrelated website or an HTML form.
		if origin := r.Header.Get("Origin"); origin != "" {
			parsed, err := url.Parse(origin)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
				!strings.EqualFold(parsed.Host, r.Host) || parsed.User != nil || parsed.Path != "" ||
				parsed.RawQuery != "" || parsed.Fragment != "" {
				http.Error(w, "Power actions require the same origin", http.StatusForbidden)
				return
			}
		}
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "Cross-site power actions are not allowed", http.StatusForbidden)
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			http.Error(w, "Power actions require application/json", http.StatusUnsupportedMediaType)
			return
		}
		var request struct {
			Action string `json:"action"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			http.Error(w, "Invalid power action request", http.StatusBadRequest)
			return
		}
		if err := decoder.Decode(new(interface{})); !errors.Is(err, io.EOF) {
			http.Error(w, "Invalid power action request", http.StatusBadRequest)
			return
		}
		command := ""
		switch request.Action {
		case "off":
			command = "poweroff"
		case "reboot":
			command = "reboot"
		default:
			http.Error(w, "Choose off or reboot", http.StatusBadRequest)
			return
		}
		playbackCtx, cancelPlayback := context.WithTimeout(r.Context(), 10*time.Second)
		if err := prepare(playbackCtx); err != nil {
			log.Warn().Err(err).Msg("Could not pause playback; continuing with host power action")
		}
		cancelPlayback()
		// Give the power command its own deadline even if playback timed out.
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		// Fixed arguments, no shell. --no-block queues the systemd job so the
		// response can reach the browser before shutdown completes.
		if err := run(ctx, "sudo", "-n", "systemctl", "--no-block", command); err != nil {
			http.Error(w, "Power action failed; check service logs and systemctl permissions", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{"action": request.Action, "message": "Power action requested"})
	}
}
