package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"
)

const startupSoundLimit = 30 * time.Second

var startupCue *startupSoundPlayer

// Persist output ownership before changing MPD. A process restart can then
// recover the outputs even if the cue's temporary HTTP server has disappeared.
type startupSoundRecord struct {
	Boot      string   `json:"boot"`
	Server    string   `json:"server"`
	Partition string   `json:"partition,omitempty"`
	Outputs   []string `json:"outputs,omitempty"`
	Complete  bool     `json:"complete"`
}

type startupSoundPlayer struct {
	file, host, port, recordPath string
	ctx                          context.Context
	cancel                       context.CancelFunc
	done                         chan struct{}
	bootID                       func() (string, error)
	busy                         func() bool
	pollInterval                 time.Duration
	readyTimeout                 time.Duration
	playTimeout                  time.Duration
	cleanupErr                   error
}

func configuredStartupSound() string {
	value := os.Getenv("AL_STARTUP_SOUND")
	if strings.TrimSpace(value) == "" {
		return ""
	}
	return expandHomePath(os.ExpandEnv(value))
}

func newStartupSoundPlayer(parent context.Context, file, host, port, db string) *startupSoundPlayer {
	ctx, cancel := context.WithCancel(parent)
	return &startupSoundPlayer{
		file: file, host: host, port: port,
		recordPath: filepath.Join(db, "startup-sound.json"),
		ctx:        ctx, cancel: cancel, done: make(chan struct{}),
		pollInterval: 100 * time.Millisecond, readyTimeout: 30 * time.Second, playTimeout: startupSoundLimit,
		busy: startupSpotifyBusy,
		bootID: func() (string, error) {
			data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
			return strings.TrimSpace(string(data)), err
		},
	}
}

func startupSpotifyBusy() bool {
	if spotify == nil {
		return false
	}
	spotify.mu.Lock()
	defer spotify.mu.Unlock()
	return spotify.connected && spotify.deviceActive && (spotify.status == "playing" || spotify.status == "buffering")
}

func (s *startupSoundPlayer) server() string {
	return (&mpdAudioHandoff{host: s.host, port: s.port}).server()
}

func (s *startupSoundPlayer) command(fn func(*mpdAudioConnection) error) error {
	return withMPDAudio(s.host, s.port, fn)
}

func (s *startupSoundPlayer) save(record startupSoundRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.recordPath), ".startup-sound-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), s.recordPath)
}

func (s *startupSoundPlayer) run() {
	defer close(s.done)
	defer s.cancel()
	if err := s.playOnce(); err != nil && !errors.Is(err, context.Canceled) {
		log.Warn().Err(err).Msg("Startup sound skipped or interrupted")
	}
}

func (s *startupSoundPlayer) playOnce() error {
	data, err := os.ReadFile(s.recordPath)
	if errors.Is(err, os.ErrNotExist) && s.file == "" {
		return nil // Disabled: do not contact MPD or create state files.
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !isLoopbackHost(s.host) {
		return errors.New("startup sound requires a local MPD host (localhost or a loopback address)")
	}
	lock, err := os.OpenFile(s.recordPath+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil // Another instance owns this boot's cue/recovery.
		}
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	// Re-read after locking; another instance may have finished in the meantime.
	data, err = os.ReadFile(s.recordPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var previous startupSoundRecord
	if len(data) > 0 {
		if err := json.Unmarshal(data, &previous); err != nil {
			return fmt.Errorf("read startup sound recovery record: %w", err)
		}
		if previous.Partition != "" && !strings.HasPrefix(previous.Partition, "audioloader-startup-") {
			return errors.New("invalid startup sound recovery partition")
		}
	}
	boot, err := s.bootID()
	if err != nil || boot == "" {
		return fmt.Errorf("cannot identify system boot: %v", err)
	}
	if previous.Complete && previous.Boot == boot {
		return nil
	}
	if s.file == "" && previous.Partition == "" {
		return nil
	}
	pending := previous.Partition != "" && !previous.Complete
	if err := s.waitReady(pending); err != nil {
		if pending {
			s.cleanupErr = err
		}
		return err
	}
	if previous.Partition != "" && !previous.Complete {
		if previous.Server != s.server() {
			return errors.New("pending startup sound belongs to a different MPD server")
		}
		if err := s.cleanup(previous); err != nil {
			s.cleanupErr = err
			return err
		}
		previous.Complete = true
		previous.Partition, previous.Outputs = "", nil
		if err := s.save(previous); err != nil {
			return err
		}
		if previous.Boot == boot {
			return nil
		}
	}
	if s.file == "" {
		return nil
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	record := startupSoundRecord{Boot: boot, Server: s.server(), Complete: true}
	var outputs []mpdAudioOutput
	var status map[string]string
	if err := s.command(func(w *mpdAudioConnection) error {
		var err error
		status, err = startupStatus(w)
		if err == nil {
			outputs, err = w.outputs()
		}
		return err
	}); err != nil {
		return err
	}
	if status["state"] == "play" || s.busy() {
		return s.save(record) // Do not interrupt resumed music; do not retry this boot.
	}
	for _, output := range outputs {
		if output.Enabled {
			record.Outputs = append(record.Outputs, output.Name)
		}
	}
	if len(record.Outputs) == 0 {
		return s.save(record)
	}
	uri, stopServing, err := serveStartupSound(s.file)
	if err != nil {
		return err
	}
	defer stopServing()
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return err
	}
	record.Partition = "audioloader-startup-" + hex.EncodeToString(token[:])
	record.Complete = false
	if err := s.save(record); err != nil {
		return err
	}
	// Cleanup uses a fresh connection and is deliberately independent of the
	// canceled playback context, so a user action can safely take over afterwards.
	defer func() {
		if err := s.cleanup(record); err != nil {
			s.cleanupErr = err
			log.Error().Err(err).Msg("Startup sound cleanup failed; restart Audioloader to retry recovery")
			return
		}
		record.Complete, record.Partition, record.Outputs = true, "", nil
		if err := s.save(record); err != nil {
			log.Error().Err(err).Msg("Could not save startup sound completion")
		}
	}()
	if err := s.command(func(w *mpdAudioConnection) error {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		current, err := startupStatus(w)
		if err != nil {
			return err
		}
		if current["state"] == "play" || s.busy() {
			return context.Canceled
		}
		if _, err := w.command("newpartition " + mpdQuote(record.Partition)); err != nil {
			return err
		}
		if _, err := w.command("partition " + mpdQuote(record.Partition)); err != nil {
			return err
		}
		for _, name := range record.Outputs {
			if err := s.ctx.Err(); err != nil {
				return err
			}
			if _, err := w.command("moveoutput " + mpdQuote(name)); err != nil {
				return err
			}
		}
		if err := enableStartupOutputs(w, record.Outputs); err != nil {
			return err
		}
		commands := []string{"repeat 0", "random 0", "consume 0", "single 1", "crossfade 0"}
		if volume, err := strconv.Atoi(status["volume"]); err == nil && volume >= 0 && volume <= 100 {
			commands = append(commands, fmt.Sprintf("setvol %d", volume))
		}
		commands = append(commands, "addid "+mpdQuote(uri))
		for _, command := range commands {
			if _, err := w.command(command); err != nil {
				return err
			}
		}
		if err := s.ctx.Err(); err != nil {
			return err
		}
		_, err = w.command("play 0")
		return err
	}); err != nil {
		return err
	}
	log.Info().Msg("Playing MPD startup sound")
	return s.waitFinished(record.Partition)
}

func (s *startupSoundPlayer) waitReady(recovering bool) error {
	deadline := time.NewTimer(s.readyTimeout)
	defer deadline.Stop()
	ctx := s.ctx
	if recovering {
		ctx = context.Background() // Cancellation must still return borrowed outputs.
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.command(func(w *mpdAudioConnection) error { _, err := startupStatus(w); return err }); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("MPD was not ready for the startup sound within the startup timeout")
		case <-time.After(s.pollInterval):
		}
	}
}

func (s *startupSoundPlayer) waitFinished(partition string) error {
	deadline := time.NewTimer(s.playTimeout)
	defer deadline.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-deadline.C:
			return errors.New("startup sound exceeded the 30-second playback limit")
		case <-time.After(s.pollInterval):
		}
		finished := s.busy()
		err := s.command(func(w *mpdAudioConnection) error {
			status, err := startupStatus(w)
			if err != nil {
				return err
			}
			if status["state"] == "play" {
				finished = true // Another MPD client started the normal queue.
			}
			if _, err := w.command("partition " + mpdQuote(partition)); err != nil {
				return err
			}
			status, err = startupStatus(w)
			if err == nil && status["state"] != "play" {
				finished = true
			}
			if status["error"] != "" {
				return fmt.Errorf("startup sound playback: %s", status["error"])
			}
			return err
		})
		if err != nil || finished {
			return err
		}
	}
}

func (s *startupSoundPlayer) cleanup(record startupSoundRecord) error {
	return s.command(func(w *mpdAudioConnection) error {
		rows, err := w.command("listpartitions")
		if err != nil {
			return err
		}
		found := false
		for _, row := range rows {
			if row == "partition: "+record.Partition {
				found = true
			}
		}
		if !found {
			return nil // MPD restarted, or setup stopped before creating the partition.
		}
		if _, err := w.command("partition " + mpdQuote(record.Partition)); err != nil {
			return err
		}
		if _, err := w.command("stop"); err != nil {
			return err
		}
		if _, err := w.command(`partition "default"`); err != nil {
			return err
		}
		for _, name := range record.Outputs {
			if _, err := w.command("moveoutput " + mpdQuote(name)); err != nil {
				// Setup may have failed before moving this output, or a user
				// may have already reclaimed it for the default partition.
				outputs, queryErr := w.outputs()
				alreadyRestored := false
				for _, output := range outputs {
					if output.Name == name && output.Enabled {
						alreadyRestored = true
					}
				}
				if queryErr != nil || !alreadyRestored {
					return err
				}
			}
		}
		if err := enableStartupOutputs(w, record.Outputs); err != nil {
			return err
		}
		_, err = w.command("delpartition " + mpdQuote(record.Partition))
		return err
	})
}

func enableStartupOutputs(w *mpdAudioConnection, names []string) error {
	outputs, err := w.outputs()
	if err != nil {
		return err
	}
	for _, output := range outputs {
		for _, name := range names {
			if output.Name == name && !output.Enabled {
				if _, err := w.command(fmt.Sprintf("enableoutput %d", output.ID)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func startupStatus(w *mpdAudioConnection) (map[string]string, error) {
	rows, err := w.command("status")
	status := make(map[string]string)
	for _, row := range rows {
		if key, value, ok := strings.Cut(row, ": "); ok {
			status[key] = value
		}
	}
	return status, err
}

func mpdQuote(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", "", "\r", "").Replace(value) + `"`
}

// The URL is loopback-only, unguessable, and exists only while playing the cue.
// Each request gets an independent reader for MPD's HEAD/range requests.
func serveStartupSound(path string) (string, func(), error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return "", nil, fmt.Errorf("startup sound must be a readable regular file: %s", path)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		f.Close()
		return "", nil, err
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		listener.Close()
		f.Close()
		return "", nil, err
	}
	endpoint := "/" + hex.EncodeToString(token[:]) + "/sound" + filepath.Ext(path)
	server := &http.Server{ReadHeaderTimeout: 3 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != endpoint {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, info.Name(), info.ModTime(), io.NewSectionReader(f, 0, info.Size()))
	})}
	go func() { _ = server.Serve(listener) }()
	return "http://" + listener.Addr().String() + endpoint, func() { _ = server.Close(); _ = f.Close() }, nil
}

func (s *startupSoundPlayer) interrupt(ctx context.Context) error {
	s.cancel()
	select {
	case <-s.done:
		return s.cleanupErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func interruptStartupSound(ctx context.Context) error {
	if startupCue == nil {
		return nil
	}
	return startupCue.interrupt(ctx)
}

func interruptStartupSoundRequest(r *http.Request) error {
	if startupCue == nil {
		return nil
	}
	switch r.URL.Path {
	case "/play", "/pause", "/playpause", "/next", "/prev", "/stop", "/seek", "/volume",
		"/addplay", "/play_file", "/queue_add", "/queue_play", "/queue_remove", "/queue_clear", "/toggleoutput":
	default:
		return nil
	}
	host, port, err := requestMPDServer(r)
	if err != nil {
		return nil // Let the usual request validation report the bad target.
	}
	if port == startupCue.port && (strings.EqualFold(host, startupCue.host) || isLoopbackHost(host) && isLoopbackHost(startupCue.host)) {
		return startupCue.interrupt(r.Context())
	}
	return nil
}
