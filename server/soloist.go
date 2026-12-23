package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/net/websocket"
)

// Soloist's API and audio shim are local to the same host as this MPD server.
// No Spotify credentials are needed by the integration: only the daemon has them.
var spotify *soloistClient

var errPlaybackChanged = errors.New("playback source changed")

type soloistEntity struct {
	URI         string `json:"uri"`
	Decorations struct {
		Identity struct{ Name string } `json:"identity"`
		Playback struct {
			DurationMS float64 `json:"duration_ms"`
		} `json:"playback"`
		Parent struct {
			Entity *soloistEntity `json:"entity"`
		} `json:"parent"`
		Creators []struct {
			Entity *soloistEntity `json:"entity"`
		} `json:"creators"`
		VisualIdentity struct {
			Cover []struct{ URL, Size string } `json:"cover"`
		} `json:"visual_identity"`
	} `json:"decorations"`
}

type soloistPosition struct {
	PositionMS  float64 `json:"position_ms"`
	TimestampMS float64 `json:"timestamp_ms"`
	Speed       float64 `json:"speed"`
}

type soloistEvent struct {
	Type     string           `json:"type"`
	Status   string           `json:"status"`
	Command  string           `json:"command"`
	Message  string           `json:"message"`
	LoggedIn *bool            `json:"logged_in"`
	IsActive *bool            `json:"is_active"`
	Volume   *int             `json:"volume"`
	Item     *soloistEntity   `json:"item"`
	Position *soloistPosition `json:"position"`
}

type soloistPending struct {
	command string
	result  chan error
}

type soloistClient struct {
	url, yieldPath, pidPath, mpdHost, mpdPort string
	stopLocal                                 func() error
	restoreLocal                              func() error
	waitRelease                               func(context.Context) error
	mu                                        sync.Mutex
	conn                                      *websocket.Conn
	connected, loggedIn, deviceActive         bool
	selected, yielded, handoff, stopped       bool
	playing                                   bool
	audioReleased                             bool
	status                                    string
	item                                      soloistEntity
	position                                  soloistPosition
	volume                                    int
	changed                                   chan struct{}
	wake                                      chan struct{}
	pending                                   *soloistPending
	commands, actions                         sync.Mutex
}

func newSoloistClient(endpoint, yieldPath, pidPath, host, port string) *soloistClient {
	// EnvironmentFile values are not interpreted by a shell. Expand the common
	// home-relative form so the app and launcher signal the same file.
	yieldPath = expandHomePath(yieldPath)
	s := &soloistClient{
		url: endpoint, yieldPath: yieldPath, pidPath: pidPath, mpdHost: host, mpdPort: port,
		changed: make(chan struct{}), wake: make(chan struct{}, 1), volume: 50,
	}
	outputs := &mpdAudioHandoff{host: host, port: port, path: filepath.Join(filepath.Dir(yieldPath), "mpd-outputs.json")}
	s.stopLocal = outputs.suspend
	s.restoreLocal = func() error {
		if s.usesPulse() {
			return nil // Do not reopen an old ALSA reservation behind PipeWire.
		}
		return outputs.restore()
	}
	s.waitRelease = s.waitALSARelease
	return s
}

func (s *soloistClient) notifyLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *soloistClient) changes() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

func (s *soloistClient) matches(r *http.Request) bool {
	if s == nil {
		return false
	}
	host, port, err := requestMPDServer(r)
	return err == nil && port == s.mpdPort && (strings.EqualFold(host, s.mpdHost) || (isLoopbackHost(host) && isLoopbackHost(s.mpdHost)))
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	return net.ParseIP(host).IsLoopback()
}

func (s *soloistClient) run(ctx context.Context) {
	go s.arbitrate(ctx)
	for ctx.Err() == nil {
		config, err := websocket.NewConfig(s.url, "http://localhost")
		if err != nil {
			log.Error().Err(err).Msg("Invalid AL_SOLOIST_URL")
			return
		}
		config.Dialer = &net.Dialer{Timeout: 3 * time.Second}
		dialCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		conn, err := config.DialContext(dialCtx)
		cancel()
		if err == nil {
			// The frame-oriented JSON codec treats a fragment as a complete
			// document. Read the byte stream instead: Soloist may split large
			// events across frames, with heartbeats between the fragments.
			input := &io.LimitedReader{R: conn}
			decoder := json.NewDecoder(input)
			s.mu.Lock()
			s.conn, s.connected = conn, true
			s.notifyLocked()
			s.mu.Unlock()
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			for {
				input.N = 2 << 20 // Bound bytes read for each event, not the session.
				var event soloistEvent
				if err = decoder.Decode(&event); err != nil {
					break
				}
				s.handleEvent(event)
			}
			stop()
			_ = conn.Close()
			if ctx.Err() == nil {
				log.Warn().Err(err).Msg("Soloist WebSocket connection lost; reconnecting")
			}
		}
		s.mu.Lock()
		s.conn, s.connected, s.loggedIn, s.deviceActive = nil, false, false, false
		s.status, s.playing = "idle", false
		if s.pending != nil {
			select {
			case s.pending.result <- errors.New("Soloist disconnected"):
			default:
			}
		}
		s.notifyLocked()
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (s *soloistClient) handleEvent(event soloistEvent) {
	s.mu.Lock()
	if event.LoggedIn != nil {
		s.loggedIn = *event.LoggedIn
	}
	if event.IsActive != nil {
		if *event.IsActive && !s.deviceActive && !s.handoff {
			s.yielded = false
		}
		s.deviceActive = *event.IsActive
	}
	if event.Status != "" {
		if (event.Status == "playing" || event.Status == "buffering") && !s.playing && !s.handoff {
			s.yielded, s.stopped = false, false
		}
		// Freeze/interpolate at a status transition, even without position_sync.
		s.position.PositionMS = s.elapsedLocked() * 1000
		s.position.TimestampMS = float64(time.Now().UnixMilli())
		if event.Status == "playing" {
			s.position.Speed = 1
		} else {
			s.position.Speed = 0
		}
		s.status = event.Status
		if event.Status == "playing" {
			s.playing = true
		} else if event.Status == "paused" {
			s.playing = false
		}
	}
	if event.Item != nil && event.Item.URI != "" {
		if event.Item.URI != s.item.URI {
			s.position = soloistPosition{TimestampMS: float64(time.Now().UnixMilli())}
			if s.playing {
				s.position.Speed = 1
			}
		}
		s.item = *event.Item
	}
	if event.Position != nil {
		s.position = *event.Position
		if delta := float64(time.Now().UnixMilli()) - s.position.TimestampMS; delta < -2000 || delta > 2000 {
			s.position.TimestampMS = float64(time.Now().UnixMilli())
		}
	}
	if event.Volume != nil {
		s.volume = *event.Volume
	}
	if p := s.pending; p != nil {
		var result error
		matched := event.Type == "command_result" && event.Command == p.command || event.Type == "playback_state" && p.command == "get_state"
		if event.Type == "error" {
			result, matched = errors.New(event.Message), true
		}
		if matched {
			select {
			case p.result <- result:
			default:
			}
		}
	}
	// Waking readers only for playback changes avoids waking on every queue event.
	switch event.Type {
	case "auth_state", "device_changed", "playback_state", "playback_changed", "track_changed", "position_sync", "volume_changed":
		s.notifyLocked()
	}
	s.mu.Unlock()
	if event.Type == "auth_state" && event.LoggedIn != nil && *event.LoggedIn {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = s.send(ctx, "get_state", nil)
		}()
	}
}

func (s *soloistClient) send(ctx context.Context, command string, fields map[string]interface{}) error {
	s.commands.Lock()
	defer s.commands.Unlock()
	s.mu.Lock()
	conn := s.conn
	if conn == nil || !s.loggedIn {
		s.mu.Unlock()
		return errors.New("Soloist is not connected and logged in")
	}
	pending := &soloistPending{command: command, result: make(chan error, 1)}
	s.pending = pending
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.pending = nil
		s.mu.Unlock()
	}()
	if fields == nil {
		fields = make(map[string]interface{})
	}
	fields["type"], fields["command"] = "command", command
	_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	err := websocket.JSON.Send(conn, fields)
	// Receive also writes automatic pong frames. An expired command deadline
	// would make the next server heartbeat disconnect this healthy connection.
	_ = conn.SetWriteDeadline(time.Time{})
	if err != nil {
		return err
	}
	select {
	case err := <-pending.result:
		return err
	case <-ctx.Done():
		_ = conn.Close()
		return ctx.Err()
	case <-time.After(3 * time.Second):
		// There are no request IDs in this protocol. Reconnect after a timeout so
		// a late acknowledgement cannot be mistaken for a subsequent command.
		_ = conn.Close()
		return errors.New("Soloist command timed out")
	}
}

func (s *soloistClient) arbitrate(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-ticker.C:
		}
		s.actions.Lock()
		s.mu.Lock()
		available := s.connected && s.loggedIn && s.deviceActive
		resetVolume := available && s.usesPulse() && s.fixedVolume() && s.volume != 100
		claim := available && (!s.selected || s.audioReleased) && !s.yielded && !s.handoff && (s.status == "playing" || s.status == "buffering")
		release := s.selected && !available
		s.mu.Unlock()
		if resetVolume {
			if err := s.send(ctx, "set_volume", map[string]interface{}{"volume": 100}); err != nil {
				log.Warn().Err(err).Msg("Could not restore fixed Spotify volume")
			}
		}
		if claim {
			if err := interruptStartupSound(ctx); err != nil {
				log.Warn().Err(err).Msg("Could not finish startup sound before Spotify takeover")
				s.actions.Unlock()
				continue
			}
			if err := s.stopLocal(); err != nil {
				log.Warn().Err(err).Msg("Could not release MPD outputs for Spotify takeover")
			} else if err := s.allowAudio(); err != nil {
				log.Error().Err(err).Msg("Could not release Soloist's ALSA handoff")
			} else {
				s.mu.Lock()
				s.selected, s.stopped = true, false
				s.notifyLocked()
				s.mu.Unlock()
			}
		} else if release {
			if err := s.yieldAudio(ctx); err != nil {
				log.Warn().Err(err).Msg("Could not release Spotify's ALSA device")
				s.actions.Unlock()
				continue
			}
			if err := s.restoreLocal(); err != nil {
				log.Warn().Err(err).Msg("Could not restore MPD outputs")
				s.actions.Unlock()
				continue
			}
			s.mu.Lock()
			s.selected = false
			s.notifyLocked()
			s.mu.Unlock()
		}
		s.actions.Unlock()
	}
}

func (s *soloistClient) allowAudio() error {
	err := os.Remove(s.yieldPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.mu.Lock()
	s.audioReleased = false
	s.mu.Unlock()
	return nil
}

func (s *soloistClient) yieldAudio(ctx context.Context) error {
	if s.usesPulse() {
		return nil // The sound server owns ALSA; clients need no hardware handoff.
	}
	if err := os.MkdirAll(filepath.Dir(s.yieldPath), 0700); err != nil {
		return err
	}
	if err := os.WriteFile(s.yieldPath, nil, 0600); err != nil {
		return err
	}
	s.mu.Lock()
	s.audioReleased = true
	s.mu.Unlock()
	return s.waitRelease(ctx)
}

func (s *soloistClient) prepareLocal(ctx context.Context) error {
	s.actions.Lock()
	defer s.actions.Unlock()
	s.mu.Lock()
	s.handoff = true
	active := s.connected && s.loggedIn && s.deviceActive
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.handoff = false; s.mu.Unlock() }()
	if active {
		if err := s.send(ctx, "pause", nil); err != nil {
			return err
		}
	}
	if err := s.yieldAudio(ctx); err != nil {
		return err
	}
	if err := s.restoreLocal(); err != nil {
		return err
	}
	s.mu.Lock()
	s.selected, s.yielded = false, true
	s.notifyLocked()
	s.mu.Unlock()
	return nil
}

// Pause the local Connect session before shutdown without seeking, releasing
// outputs, or touching Spotify playback on a different device.
func (s *soloistClient) pauseForPower(ctx context.Context) (bool, error) {
	if s == nil {
		return false, nil
	}
	s.actions.Lock()
	defer s.actions.Unlock()
	s.mu.Lock()
	active := s.connected && s.loggedIn && s.deviceActive
	playing := s.status == "playing" || s.status == "buffering"
	s.mu.Unlock()
	if !active || !playing {
		return active, nil
	}
	return true, s.send(ctx, "pause", nil)
}

func (s *soloistClient) control(ctx context.Context, command string, fields map[string]interface{}) error {
	s.actions.Lock()
	defer s.actions.Unlock()
	s.mu.Lock()
	active := s.connected && s.loggedIn && s.deviceActive && s.selected
	status := s.status
	restart := command == "skip_prev" && s.elapsedLocked() > 5
	seekPosition := 0.0
	if command == "seek" {
		if !active || s.stopped || s.item.URI == "" || s.item.Decorations.Playback.DurationMS <= 0 {
			s.mu.Unlock()
			return errSeekUnavailable
		}
		if expected, _ := fields["track_id"].(string); expected != "" && expected != s.item.URI {
			s.mu.Unlock()
			return errSeekTrackChanged
		}
		seekPosition, _ = fields["position_ms"].(float64)
		seekPosition = math.Min(seekPosition, s.item.Decorations.Playback.DurationMS)
		fields = map[string]interface{}{"position_ms": seekPosition}
	}
	s.mu.Unlock()
	if !active {
		return errors.New("Spotify is not the selected local playback source")
	}
	if command == "playpause" {
		command = "play"
		if status == "playing" {
			command = "pause"
		}
	}
	if restart {
		command = "seek"
		fields = map[string]interface{}{"position_ms": 0}
	}
	stop := command == "stop"
	if stop {
		command = "pause" // Soloist has no stop command; pause, rewind, and release ALSA.
	}
	if command == "play" {
		if err := s.stopLocal(); err != nil {
			return err
		}
		if err := s.allowAudio(); err != nil {
			return err
		}
	}
	if err := s.send(ctx, command, fields); err != nil {
		return err
	}
	var rewindErr error
	if stop {
		rewindErr = s.send(ctx, "seek", map[string]interface{}{"position_ms": 0})
		// Stop still releases audio if Spotify rejects the rewind.
		if err := s.yieldAudio(ctx); err != nil {
			return errors.Join(rewindErr, err)
		}
	}
	s.mu.Lock()
	if restart || stop && rewindErr == nil || command == "seek" {
		// Reflect rewinds immediately, so another Previous press can skip back
		// without waiting for Soloist's next position update.
		s.position.PositionMS = seekPosition
		s.position.TimestampMS = float64(time.Now().UnixMilli())
	}
	if stop && rewindErr == nil {
		s.position.Speed = 0
	}
	if command == "play" {
		s.stopped, s.yielded = false, false
	} else if stop {
		s.stopped, s.yielded = true, true
	}
	s.notifyLocked()
	s.mu.Unlock()
	return rewindErr
}

func (s *soloistClient) elapsedLocked() float64 {
	ms := s.position.PositionMS
	if s.status == "playing" && !s.stopped && s.position.TimestampMS != 0 {
		ms += (float64(time.Now().UnixMilli()) - s.position.TimestampMS) * s.position.Speed
	}
	return math.Max(0, ms/1000)
}

func (s *soloistClient) fixedVolume() bool {
	_, err := os.Stat(filepath.Join(filepath.Dir(s.yieldPath), "fixed-volume"))
	return err == nil
}

func (s *soloistClient) snapshot() (map[string]interface{}, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.connected || !s.loggedIn || !s.deviceActive || !s.selected {
		return nil, false
	}
	state := "pause"
	if s.stopped {
		state = "stop"
	} else if s.playing {
		state = "play"
	}
	artists := []string{}
	for _, creator := range s.item.Decorations.Creators {
		if creator.Entity != nil && creator.Entity.Decorations.Identity.Name != "" {
			artists = append(artists, creator.Entity.Decorations.Identity.Name)
		}
	}
	album := ""
	if parent := s.item.Decorations.Parent.Entity; parent != nil {
		album = parent.Decorations.Identity.Name
	}
	art := ""
	for _, cover := range s.item.Decorations.VisualIdentity.Cover {
		if art == "" || cover.Size == "large" {
			art = cover.URL
		}
		if cover.Size == "large" {
			break
		}
	}
	title := s.item.Decorations.Identity.Name
	if title == "" {
		title = "Spotify"
	}
	duration := s.item.Decorations.Playback.DurationMS / 1000
	elapsed := s.elapsedLocked()
	if duration > 0 {
		elapsed = math.Min(elapsed, duration)
	}
	volume, fixed := s.volume, s.fixedVolume()
	if fixed {
		volume = 100
	}
	return processCurrentSong(map[string]interface{}{
		"source": "spotify", "state": state, "Title": title, "Artist": strings.Join(artists, ", "),
		"Album": album, "file": s.item.URI, "albumart": art, "duration": duration, "elapsed": elapsed,
		"volume": volume, "volume_fixed": fixed, "outputs": []map[string]string{},
	}), true
}

func (s *soloistClient) respond(w http.ResponseWriter, r *http.Request) bool {
	if !s.matches(r) {
		return false
	}
	snapshot, selected := s.snapshot()
	if !selected {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(snapshot)
	return true
}

func prepareLocalPlayback(r *http.Request) error {
	if spotify.matches(r) {
		return spotify.prepareLocal(r.Context())
	}
	return nil
}

func routeSpotifyCommand(w http.ResponseWriter, r *http.Request) bool {
	commands := map[string]string{"/play": "play", "/pause": "pause", "/playpause": "playpause", "/stop": "stop", "/next": "skip_next", "/prev": "skip_prev", "/volume": "set_volume", "/seek": "seek"}
	command, supported := commands[r.URL.Path]
	if !supported {
		return false
	}
	source := r.URL.Query().Get("source")
	if source == "mpd" || source != "spotify" && !spotify.matches(r) {
		return false
	}
	if spotify == nil || !spotify.matches(r) {
		http.Error(w, "Spotify is not configured for this MPD server", http.StatusConflict)
		return true
	}
	_, selected := spotify.snapshot()
	if !selected && source != "spotify" {
		return false
	}
	fields := map[string]interface{}{}
	if command == "seek" {
		position, err := parseSeekPosition(r.URL.Query().Get("position"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		fields["position_ms"] = math.Round(position * 1000)
		expected := r.URL.Query().Get("track_id")
		if expected == "" {
			expected = r.URL.Query().Get("file")
		}
		fields["track_id"] = expected
	}
	if command == "set_volume" {
		if spotify.fixedVolume() {
			http.Error(w, "Spotify output is fixed at 100%; use the amplifier volume control", http.StatusConflict)
			return true
		}
		volume, err := strconv.Atoi(r.URL.Query().Get("value"))
		if err != nil || volume < 0 || volume > 100 {
			http.Error(w, "Invalid volume (0-100)", http.StatusBadRequest)
			return true
		}
		fields["volume"] = volume
	}
	if err := spotify.control(r.Context(), command, fields); err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, errSeekTrackChanged) || errors.Is(err, errSeekUnavailable) {
			status = http.StatusConflict
		}
		http.Error(w, "Spotify control failed: "+err.Error(), status)
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"message": "Spotify command accepted"})
	return true
}

// MPD's client type mutates internal pointers in Close, so it cannot safely be
// closed while Idle starts on another goroutine. A net.Conn supports concurrent
// close/read and lets Spotify events wake MPD's long poll without that race.
func waitForMPDChange(r *http.Request, changed <-chan struct{}) error {
	host, port, err := requestMPDServer(r)
	if err != nil {
		return err
	}
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(r.Context(), "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(r.Context(), func() { _ = conn.Close() })
	defer stop()
	text := textproto.NewConn(conn)
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	greeting, err := text.ReadLine()
	if err != nil || !strings.HasPrefix(greeting, "OK MPD ") {
		return fmt.Errorf("MPD greeting: %q: %v", greeting, err)
	}
	if _, err := fmt.Fprint(conn, "idle playlist player mixer output\n"); err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
	done := make(chan error, 1)
	go func() {
		for {
			line, err := text.ReadLine()
			if err != nil {
				done <- err
				return
			}
			if line == "OK" {
				done <- nil
				return
			}
			if strings.HasPrefix(line, "ACK") {
				done <- errors.New(line)
				return
			}
		}
	}()
	select {
	case <-changed:
		return errPlaybackChanged
	case <-r.Context().Done():
		return r.Context().Err()
	case err := <-done:
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return errMPDIdleTimeout
		}
		return err
	}
}

// The shim holds ALSA across pause. Wait for its actual PCM owner to disappear
// after touching APULSE_YIELD_PATH, with a bounded fallback when procfs is absent.
func (s *soloistClient) waitALSARelease(ctx context.Context) error {
	if s.usesPulse() {
		return nil
	}
	pidBytes, _ := os.ReadFile(s.pidPath)
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	paths, _ := filepath.Glob("/proc/asound/card*/pcm*p/sub*/status")
	if err != nil || pid < 1 || len(paths) == 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
			return nil
		}
	}
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		held := false
		for _, path := range paths {
			data, err := os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("check ALSA handoff: %w", err)
			}
			for _, line := range strings.Split(string(data), "\n") {
				fields := strings.Fields(strings.ReplaceAll(line, ":", " "))
				if len(fields) == 2 && fields[0] == "owner_pid" {
					owner := fields[1]
					// ALSA may report an audio thread or Soloist child process.
					comm, _ := os.ReadFile(filepath.Join("/proc", owner, "comm"))
					status, _ := os.ReadFile(filepath.Join("/proc", owner, "status"))
					owns := owner == strconv.Itoa(pid) || strings.TrimSpace(string(comm)) == "soloist"
					for _, field := range strings.Split(string(status), "\n") {
						if strings.HasPrefix(field, "Tgid:") && strings.TrimSpace(strings.TrimPrefix(field, "Tgid:")) == strconv.Itoa(pid) {
							owns = true
						}
					}
					if owns {
						held = true
					}
				}
			}
		}
		if !held {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("Soloist did not release its ALSA device")
		case <-time.After(50 * time.Millisecond):
		}
	}
}
