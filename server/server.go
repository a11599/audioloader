package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/ioutil"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/krisek/gompd/mpd"
	"github.com/rs/cors"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

var errMPDIdleTimeout = errors.New("mpd idle timeout")
var errResponseSent = errors.New("response already sent")

type FileInfo struct {
	Directory    string                 `json:"directory,omitempty"`
	LastModified string                 `json:"last-modified"`
	Count        map[string]interface{} `json:"count,omitempty"`
	Artist       string                 `json:"artist,omitempty"`
	File         string                 `json:"file,omitempty"`
	Format       string                 `json:"format,omitempty"`
	Time         string                 `json:"time,omitempty"`

	Duration string `json:"duration,omitempty"`
	Genre    string `json:"genre,omitempty"`
	Codec    string `json:"codec,omitempty"`
	Track    string `json:"track,omitempty"`
	Date     string `json:"date,omitempty"`
	Album    string `json:"album,omitempty"`
	Title    string `json:"title,omitempty"`
	Stream   string `json:"stream,omitempty"`
}

var (
	ctx = context.Background()

	clientDB           = configuredClientDB()
	mpdHost            = getEnv("AL_MPD_HOST", "localhost")
	mpdPort            = getEnv("AL_MPD_PORT", "6600")
	listeningPort      = getEnv("AL_LISTENING_PORT", "3400")
	libraryPath        = expandHomePath(getEnv("AL_LIBRARY_PATH", getEnv("HOME", "/media")+"/Music"))
	logLevel           = getEnv("AL_LOG_LEVEL", "info")
	maxBackoffDuration = 256 * time.Second // Maximum backoff of 256 seconds
	maxRetryDuration   = 1 * time.Hour     // Total maximum retry duration of 1 hour
	maxConcurrentPolls = getEnvInt("AL_MAX_CONCURRENT_POLLS", 32)

	snapcastHost          = getEnv("AL_SNAPCAST_HOST", "localhost")
	sharedMPDConnections  = newMPDConnectionManager()
	pollActiveRequests    int64
	pollTotalRequests     uint64
	pollTimeouts          uint64
	pollIdleEvents        uint64
	pollErrors            uint64
	pollRejectedDuplicate uint64
	pollRejectedCapacity  uint64
	metricsPollSamples    uint64
	mpdDialAttempts       uint64
	mpdDialFailures       uint64
	mpdDialSuccesses      uint64
	pollLimiterMu         sync.Mutex
	activePollByClient    = make(map[string]struct{})
	pollSlots             = make(chan struct{}, maxConcurrentPolls)
)

type mpdMetricsSnapshot struct {
	PollActiveRequests  int64  `json:"poll_active_requests"`
	PollTotalRequests   uint64 `json:"poll_total_requests"`
	PollTimeouts        uint64 `json:"poll_timeouts"`
	PollIdleEvents      uint64 `json:"poll_idle_events"`
	PollErrors          uint64 `json:"poll_errors"`
	PollRejectDuplicate uint64 `json:"poll_reject_duplicate"`
	PollRejectCapacity  uint64 `json:"poll_reject_capacity"`
	PollSlotCapacity    int    `json:"poll_slot_capacity"`
	PollSlotInUse       int    `json:"poll_slot_in_use"`
	MPDDialAttempts     uint64 `json:"mpd_dial_attempts"`
	MPDDialFailures     uint64 `json:"mpd_dial_failures"`
	MPDDialSuccesses    uint64 `json:"mpd_dial_successes"`
	Goroutines          int    `json:"goroutines"`
}

func getMPDMetricsSnapshot() mpdMetricsSnapshot {
	return mpdMetricsSnapshot{
		PollActiveRequests:  atomic.LoadInt64(&pollActiveRequests),
		PollTotalRequests:   atomic.LoadUint64(&pollTotalRequests),
		PollTimeouts:        atomic.LoadUint64(&pollTimeouts),
		PollIdleEvents:      atomic.LoadUint64(&pollIdleEvents),
		PollErrors:          atomic.LoadUint64(&pollErrors),
		PollRejectDuplicate: atomic.LoadUint64(&pollRejectedDuplicate),
		PollRejectCapacity:  atomic.LoadUint64(&pollRejectedCapacity),
		PollSlotCapacity:    cap(pollSlots),
		PollSlotInUse:       len(pollSlots),
		MPDDialAttempts:     atomic.LoadUint64(&mpdDialAttempts),
		MPDDialFailures:     atomic.LoadUint64(&mpdDialFailures),
		MPDDialSuccesses:    atomic.LoadUint64(&mpdDialSuccesses),
		Goroutines:          runtime.NumGoroutine(),
	}
}

func maybeLogPollMetricsSnapshot() {
	sample := atomic.AddUint64(&metricsPollSamples, 1)
	if sample%50 != 0 {
		return
	}

	snapshot := getMPDMetricsSnapshot()
	log.Info().
		Str("function", "pollCurrentSongHandler").
		Int64("poll_active_requests", snapshot.PollActiveRequests).
		Uint64("poll_total_requests", snapshot.PollTotalRequests).
		Uint64("poll_timeouts", snapshot.PollTimeouts).
		Uint64("poll_idle_events", snapshot.PollIdleEvents).
		Uint64("poll_errors", snapshot.PollErrors).
		Uint64("poll_reject_duplicate", snapshot.PollRejectDuplicate).
		Uint64("poll_reject_capacity", snapshot.PollRejectCapacity).
		Int("poll_slot_capacity", snapshot.PollSlotCapacity).
		Int("poll_slot_in_use", snapshot.PollSlotInUse).
		Uint64("mpd_dial_attempts", snapshot.MPDDialAttempts).
		Uint64("mpd_dial_failures", snapshot.MPDDialFailures).
		Uint64("mpd_dial_successes", snapshot.MPDDialSuccesses).
		Int("goroutines", snapshot.Goroutines).
		Msg("MPD poll metrics snapshot")
}

func pollClientKey(r *http.Request) string {
	if clientID := r.URL.Query().Get("client_id"); clientID != "" {
		return "client_id:" + clientID
	}

	ip := r.Header.Get("X-Forwarded-For")
	if ip == "" {
		ip = r.Header.Get("X-Real-IP")
	}
	if ip == "" {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			ip = r.RemoteAddr
		} else {
			ip = host
		}
	} else {
		parts := strings.Split(ip, ",")
		ip = strings.TrimSpace(parts[0])
	}

	return ip + "|" + r.UserAgent()
}

func tryAcquireClientPoll(key string) bool {
	pollLimiterMu.Lock()
	defer pollLimiterMu.Unlock()

	if _, exists := activePollByClient[key]; exists {
		return false
	}
	activePollByClient[key] = struct{}{}
	return true
}

func releaseClientPoll(key string) {
	pollLimiterMu.Lock()
	defer pollLimiterMu.Unlock()
	delete(activePollByClient, key)
}

func tryAcquirePollSlot() bool {
	select {
	case pollSlots <- struct{}{}:
		return true
	default:
		return false
	}
}

func releasePollSlot() {
	select {
	case <-pollSlots:
	default:
	}
}

func mpdMetricsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(getMPDMetricsSnapshot())
}

type managedMPDConn struct {
	mu     sync.Mutex
	host   string
	port   string
	client *mpd.Client
}

type mpdConnectionManager struct {
	mu    sync.Mutex
	conns map[string]*managedMPDConn
}

func newMPDConnectionManager() *mpdConnectionManager {
	return &mpdConnectionManager{conns: make(map[string]*managedMPDConn)}
}

func normalizeMPDPort(port string) string {
	if port == "" {
		return mpdPort
	}
	return port
}

func (m *mpdConnectionManager) getConn(host, port, purpose string) *managedMPDConn {
	normalizedPort := normalizeMPDPort(port)
	key := fmt.Sprintf("%s:%s|%s", host, normalizedPort, purpose)

	m.mu.Lock()
	defer m.mu.Unlock()

	conn, ok := m.conns[key]
	if !ok {
		conn = &managedMPDConn{host: host, port: normalizedPort}
		m.conns[key] = conn
	}

	return conn
}

func isMPDConnectionError(err error) bool {
	if err == nil {
		return false
	}

	if errors.Is(err, errMPDIdleTimeout) {
		return true
	}

	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "reset by peer") ||
		strings.Contains(msg, "eof") ||
		strings.Contains(msg, "closed network")
}

func (m *mpdConnectionManager) withClient(host, port, purpose string, fn func(*mpd.Client) error) error {
	conn := m.getConn(host, port, purpose)

	conn.mu.Lock()
	defer conn.mu.Unlock()

	// MPD may close an unused connection while Spotify is selected. Check the
	// cached connection before running the request, so its first real command
	// does not fail. Reconnect before callbacks rather than replaying mutations.
	if conn.client != nil {
		if err := conn.client.Ping(); err != nil {
			log.Info().Err(err).Str("mpd_server", net.JoinHostPort(host, port)).
				Str("purpose", purpose).Msg("Reconnecting stale MPD connection")
			_ = conn.client.Close()
			conn.client = nil
		}
	}

	if conn.client == nil {
		retryBudget := maxRetryDuration
		if purpose == "poll-idle" {
			// Long-poll should fail fast and retry on the next HTTP poll request.
			retryBudget = 10 * time.Second
		}

		client, err := getMPDClientWithRetry(conn.host, conn.port, retryBudget)
		if err != nil {
			return err
		}
		conn.client = client
	}

	err := fn(conn.client)
	if err != nil && isMPDConnectionError(err) {
		log.Warn().Err(err).Str("mpd_server", net.JoinHostPort(host, port)).
			Str("purpose", purpose).Msg("Discarding failed MPD connection")
		_ = conn.client.Close()
		conn.client = nil
	}

	return err
}

// parseMPDServer splits a "host:port" string (IPv6 as "[::1]:6600"). A missing
// port falls back to mpdPort and a missing host to mpdHost.
func parseMPDServer(s string) (string, string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return mpdHost, mpdPort, nil
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		// No port given ("myhost", "::1", "[::1]").
		host, port = strings.Trim(s, "[]"), ""
	}
	if host == "" {
		host = mpdHost
	}
	if port == "" {
		port = mpdPort
	}
	n, perr := strconv.Atoi(port)
	if perr != nil || n < 1 || n > 65535 || strings.ContainsAny(host, " /?#@") {
		return "", "", fmt.Errorf("invalid mpd_server %q, expected host:port", s)
	}
	return host, port, nil
}

// requestMPDServer reads mpd_server=host:port from the request. The legacy
// mpd_port=N parameter (used by older clients) is still honoured and combined
// with the default host. Default: AL_MPD_HOST:AL_MPD_PORT (localhost:6600).
func requestMPDServer(r *http.Request) (string, string, error) {
	q := r.URL.Query()
	if s := q.Get("mpd_server"); s != "" {
		return parseMPDServer(s)
	}
	if p := q.Get("mpd_port"); p != "" {
		return parseMPDServer(mpdHost + ":" + p)
	}
	return mpdHost, mpdPort, nil
}

func withRequestMPDClient(r *http.Request, purpose string, fn func(*mpd.Client) error) error {
	host, port, err := requestMPDServer(r)
	if err != nil {
		return err
	}
	return sharedMPDConnections.withClient(host, port, purpose, fn)
}

// Helper function to get environment variables with a default value
func getEnv(key, defaultVal string) string {
	if value, exists := os.LookupEnv(key); exists {
		return value
	}
	return defaultVal
}

func getEnvInt(key string, defaultVal int) int {
	value := getEnv(key, strconv.Itoa(defaultVal))
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return defaultVal
	}
	return parsed
}

// getMPDClient creates a new MPD client connection using the provided host and port.
// It retries the connection in case of failure with an exponential backoff strategy.
func getMPDClient(host string, port string) (*mpd.Client, error) {
	return getMPDClientWithRetry(host, port, maxRetryDuration)
}

func getMPDClientWithRetry(host string, port string, maxTotalRetry time.Duration) (*mpd.Client, error) {
	if port == "" {
		port = mpdPort
	}
	address := fmt.Sprintf("%s:%s", host, port)

	var backoff time.Duration = 1 * time.Second
	var totalWaitTime time.Duration

	for {
		atomic.AddUint64(&mpdDialAttempts, 1)
		client, err := mpd.Dial("tcp", address)
		if err == nil {
			atomic.AddUint64(&mpdDialSuccesses, 1)
			// Success! Return the client
			return client, nil
		}
		atomic.AddUint64(&mpdDialFailures, 1)

		// Log the error
		log.Printf("Failed to connect to MPD server at %s: %v. Retrying in %v...", address, err, backoff)

		// Check if we've exceeded the maximum retry duration
		totalWaitTime += backoff
		if totalWaitTime >= maxTotalRetry {
			return nil, fmt.Errorf("could not connect to MPD server after multiple retries: %w", err)
		}

		// Sleep for the current backoff duration
		time.Sleep(backoff)

		// Increase the backoff time (exponential backoff)
		backoff *= 2
		if backoff > maxBackoffDuration {
			backoff = maxBackoffDuration // Cap the backoff at the max duration
		}
	}
}

func main() {

	// Configure zerolog
	var level zerolog.Level
	switch logLevel {
	case "debug":
		level = zerolog.DebugLevel
	case "info":
		level = zerolog.InfoLevel
	case "warn":
		level = zerolog.WarnLevel
	case "error":
		level = zerolog.ErrorLevel
	default:
		level = zerolog.WarnLevel
	}

	log.Logger = zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: "2006-01-02 15:04:05"}).
		Level(level).With().
		Timestamp().
		Logger()
	if err := os.MkdirAll(clientDB, 0700); err != nil {
		log.Fatal().Err(err).Str("path", clientDB).Msg("Cannot create client database directory")
	}
	startupCue = newStartupSoundPlayer(ctx, configuredStartupSound(), mpdHost, mpdPort, clientDB)
	if endpoint := getEnv("AL_SOLOIST_URL", ""); endpoint != "" {
		home, err := os.UserHomeDir()
		if err != nil {
			log.Fatal().Err(err).Msg("Cannot determine the Soloist service user's home directory")
		}
		root := filepath.Join(home, ".local/share/audioloader/soloist")
		spotify = newSoloistClient(endpoint, getEnv("AL_SOLOIST_YIELD_PATH", root+"/alsa.yield"), root+"/data/soloist.pid", mpdHost, mpdPort)
		go spotify.run(ctx)
	}

	http.Handle("/static/", staticHandler())
	http.HandleFunc("/power", newPowerHandler(runPowerCommand, preparePowerPlayback))

	// Set up HTTP routes
	http.HandleFunc("/cover", coverHandler)
	http.HandleFunc("/generate_randomset", generateRandomSetHandler)
	http.HandleFunc("/remove_favourite", favouritesHandler)
	http.HandleFunc("/add_favourite", favouritesHandler)
	http.HandleFunc("/radio_history", radioHistoryHandler)
	http.HandleFunc("/history", dataHandler)
	http.HandleFunc("/randomset", dataHandler)
	http.HandleFunc("/favourites", dataHandler)
	http.HandleFunc("/search_radio", searchRadioHandler)
	http.HandleFunc("/remove_history", removeHistoryHandler)
	http.HandleFunc("/listfiles", mpdProxyHandler)
	http.HandleFunc("/lsinfo", mpdProxyHandler)
	http.HandleFunc("/ls", mpdProxyHandler)
	http.HandleFunc("/search", mpdProxyHandler)
	http.HandleFunc("/library_refresh", libraryRefreshHandler)
	http.HandleFunc("/addplay", mpdProxyHandler)
	http.HandleFunc("/play_file", mpdProxyHandler)
	http.HandleFunc("/play", mpdProxyHandler)
	http.HandleFunc("/pause", mpdProxyHandler)
	http.HandleFunc("/playpause", mpdProxyHandler)
	http.HandleFunc("/next", mpdProxyHandler)
	http.HandleFunc("/prev", mpdProxyHandler)
	http.HandleFunc("/seek", mpdProxyHandler)
	http.HandleFunc("/stop", mpdProxyHandler)
	http.HandleFunc("/queue", mpdProxyHandler)
	http.HandleFunc("/queue_add", mpdProxyHandler)
	http.HandleFunc("/queue_play", mpdProxyHandler)
	http.HandleFunc("/queue_remove", mpdProxyHandler)
	http.HandleFunc("/queue_clear", mpdProxyHandler)
	http.HandleFunc("/volume", mpdProxyHandler)
	http.HandleFunc("/status", mpdProxyHandler)
	http.HandleFunc("/poll_currentsong", pollCurrentSongHandler)
	http.HandleFunc("/currentsong", currentSongHandler)
	http.HandleFunc("/count", countHandler)
	http.HandleFunc("/toggleoutput", toggleOutputHandler)
	http.HandleFunc("/debug/mpd_metrics", mpdMetricsHandler)
	http.HandleFunc("/snapcastclients", getSnapcastClientsHandler)
	http.HandleFunc("/togglesnapcastclient", toggleSnapcastClientHandler)
	http.HandleFunc("/", catchAllHandler)

	// Enable CORS
	handler := logHTTPFailures(cors.Default().Handler(http.DefaultServeMux), log.Logger)

	// Start HTTP server
	log.Info().Str("function", "main").Msg(fmt.Sprintf("Starting server on: http://localhost:%v/", listeningPort))
	listener, err := net.Listen("tcp", ":"+listeningPort)
	if err != nil {
		log.Fatal().Err(err).Msg("Cannot listen for HTTP requests")
	}
	go func() {
		if err := configureAudioBackend(ctx); err != nil {
			log.Warn().Err(err).Msg("Could not select preferred audio output")
		}
		startupCue.run()
	}()
	if err := http.Serve(listener, handler); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal().Err(err).Msg("HTTP server stopped")
	}
}

func coverHandler(w http.ResponseWriter, r *http.Request) {
	directory := r.URL.Query().Get("directory")
	log.Debug().Str("function", "coverHandler").Msg(fmt.Sprintf("Getting cover for: %s", directory))

	responseType := r.URL.Query().Get("response_type")
	if responseType == "" {
		responseType = "direct"
	}
	host, port, err := requestMPDServer(r)
	if err != nil {
		http.Error(w, "Invalid MPD server", http.StatusBadRequest)
		return
	}
	if directory == "" {
		directory = "."
	}
	key := coverCacheKey{host: strings.ToLower(host), port: normalizeMPDPort(port), directory: directory}
	cover, err := folderCovers.lookup(r.Context(), key, func() (string, error) {
		var files []mpd.Attrs
		err := withRequestMPDClient(r, "default", func(client *mpd.Client) error {
			var err error
			files, err = client.ListFiles(directory)
			return err
		})
		if err != nil {
			return "", err
		}
		return selectCover(files), nil
	})
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		log.Debug().Err(err).Msg("Error listing cover files")
		http.Error(w, "Failed to list files", http.StatusInternalServerError)
		return
	}

	// Determine response
	if responseType == "redirect" {
		var fullPath string
		if cover == "" {
			fullPath = "/static/assets/vinyl.webp"
		} else {
			fullPath = "/music" + "/" + directory + "/" + cover
		}
		http.Redirect(w, r, fullPath, http.StatusFound)
	} else {
		if cover == "" {
			serveFallbackCover(w, r)
			return
		}
		coverPath := filepath.Join(libraryPath, directory, cover)
		if _, err := os.Stat(coverPath); os.IsNotExist(err) {
			folderCovers.invalidate(key)
			log.Debug().Str("function", "coverHandler").Msg(fmt.Sprintf("Cover not found, falling back to default: %v", coverPath))
			serveFallbackCover(w, r)
			return
		}
		log.Debug().Str("function", "coverHandler").Msg(fmt.Sprintf("Serving cover: %v", coverPath))
		http.ServeFile(w, r, coverPath)
	}
}

type ClientData struct {
	History      []string `json:"history,omitempty"`
	Randomset    []string `json:"randomset,omitempty"`
	Favourites   []string `json:"favourites,omitempty"`
	RadioHistory []string `json:"radio_history,omitempty"`

	Stations map[string]StationData `json:"stations,omitempty"`
}

// StationData holds individual radio station info.
type StationData struct {
	URL         string `json:"url"`
	StationUUID string `json:"stationuuid"`
	Name        string `json:"name"`
	Favicon     string `json:"favicon"`
}

// readData reads saved client data. A list that has not been saved yet is empty.
func readData(clientID string, dataType string) (ClientData, error) {
	// Construct the file path
	clientDataFile := filepath.Join(clientDB, fmt.Sprintf("%s.%s.json", clientID, dataType))

	// Validate clientID and file path
	if clientID == "" || !filepath.HasPrefix(clientDataFile, clientDB) {
		return ClientData{}, fmt.Errorf("invalid clientID or file path")
	}

	// Check for invalid characters in the clientID
	if !regexp.MustCompile(`^[A-Za-z0-9_\-\.]+$`).MatchString(clientID) {
		return ClientData{}, fmt.Errorf("invalid characters in clientID")
	}

	// Read the file
	data, err := ioutil.ReadFile(clientDataFile)
	if errors.Is(err, os.ErrNotExist) {
		return ClientData{}, nil
	}
	if err != nil {
		return ClientData{}, fmt.Errorf("read %s: %w", clientDataFile, err)
	}

	// Unmarshal JSON into ClientData struct
	var clientdata ClientData
	if err := json.Unmarshal(data, &clientdata); err != nil {
		return ClientData{}, fmt.Errorf("parse %s: %w", clientDataFile, err)
	}

	return clientdata, nil
}

func reverse(s []map[string]interface{}) []map[string]interface{} {
	a := make([]map[string]interface{}, len(s))
	for i, v := range s {
		a[len(s)-1-i] = v
	}
	return a
}

func getRadioStationURL(stationUUID string) string {
	// Placeholder for pyradios implementation
	// Replace this with the actual implementation later
	return ""
}

func randomChoice(albums []string, k int) []string {
	n := len(albums)
	if k >= n {
		k = n
	}
	shuffled := make([]string, n)
	copy(shuffled, albums)
	rand.Shuffle(n, func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	return shuffled[:k]
}

func uniqueStrings(input []string) []string {
	uniqueMap := make(map[string]bool)
	var result []string
	for _, item := range input {
		if _, exists := uniqueMap[item]; !exists {
			uniqueMap[item] = true
			result = append(result, item)
		}
	}
	return result
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func isValidFileName(fileName string) bool {
	return regexp.MustCompile(`^[A-Za-z0-9_\-\.\/]+$`).MatchString(fileName)
}

func generateRandomSet(w http.ResponseWriter, r *http.Request) bool {
	clientID := r.URL.Query().Get("client_id")

	filter := r.URL.Query().Get("set_filter")
	clientData := ClientData{Randomset: []string{}}
	artists := make(map[string]bool)
	err := withRequestMPDClient(r, "default", func(mpdClient *mpd.Client) error {
		albums, listErr := mpdClient.List("album")
		if listErr != nil {
			return listErr
		}

		rand.Seed(time.Now().UnixNano()) // Seed for randomness

		for i := 0; len(clientData.Randomset) < 12 && i < 20; i++ {
			randomAlbums := randomChoice(albums, 12) // Get 12 random albums

			for _, album := range randomAlbums {
				albumData, searchErr := mpdClient.Search("album", album)
				if searchErr != nil {
					log.Debug().Str("function", "").Msg(fmt.Sprintf("Error searching album %s: %v\n", album, searchErr))
					continue
				}

				if len(albumData) == 0 {
					continue
				}

				artist := albumData[0]["Artist"]
				if _, exists := artists[artist]; exists {
					continue
				}

				if filter == "" || !regexp.MustCompile(filter).MatchString(albumData[0]["file"]) {
					clientData.Randomset = append(clientData.Randomset, filepath.Dir(albumData[0]["file"]))
					artists[artist] = true
				}
			}
		}

		return nil
	})
	if err != nil {
		log.Debug().Str("function", "generateRandomSet").Msg(fmt.Sprintf("Error listing albums: %v\n", err))
		http.Error(w, "failed to generate randomset", http.StatusInternalServerError)
		return false
	}

	// Ensure randomset has unique albums and limit to 12
	clientData.Randomset = uniqueStrings(clientData.Randomset)[:min(12, len(clientData.Randomset))]
	log.Debug().Str("function", "generateRandomSet").Msg(fmt.Sprintf("clientdata unique - %v", clientData.Randomset))

	// Save to file
	clientDataFile := filepath.Join(clientDB, fmt.Sprintf("%s.randomset.json", clientID))

	log.Debug().Str("function", "generateRandomSet").Msg(fmt.Sprintf("clientDataFile - %v", clientDataFile))
	log.Debug().Str("function", "generateRandomSet").Msg(fmt.Sprintf("filepath.HasPrefix(clientDataFile, clientDB)- %v %v", filepath.HasPrefix(clientDataFile, clientDB), isValidFileName(clientDataFile)))
	if clientID != "" && filepath.HasPrefix(clientDataFile, clientDB) && isValidFileName(clientDataFile) {
		file, err := os.Create(clientDataFile)
		log.Debug().Str("function", "generateRandomSet").Msg(fmt.Sprintf("clientDataFile created %v", clientDataFile))
		if err != nil {
			log.Debug().Str("function", "generateRandomSet").Msg(fmt.Sprintf("Error writing randomset file: %v\n", err))
			http.Error(w, "failed to save randomset", http.StatusInternalServerError)
			return false
		}
		defer file.Close()

		encoder := json.NewEncoder(file)
		if err := encoder.Encode(clientData); err != nil {
			log.Debug().Str("function", "generateRandomSet").Msg(fmt.Sprintf("Error encoding JSON: %v\n", err))
			http.Error(w, "failed to save randomset", http.StatusInternalServerError)
			return false
		}
	}
	return true

}

func generateRandomSetHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if generateRandomSet(w, r) {
		w.Write([]byte(`{"result": "ok"}`))
	} else {
		w.Write([]byte(`{"result": "nok"}`))
	}

}

// WriteData writes client data to a formatted JSON file.
func writeData(clientID, dataType string, clientData ClientData) error {
	clientDataFile := filepath.Join(clientDB, fmt.Sprintf("%s.%s.json", clientID, dataType))

	if clientID == "" || !filepath.HasPrefix(clientDataFile, clientDB) {
		return fmt.Errorf("invalid clientID or file path")
	}

	if !regexp.MustCompile(`^[A-Za-z0-9_\-\.]+$`).MatchString(clientID) {
		return fmt.Errorf("invalid characters in clientID")
	}

	// Use json.MarshalIndent to write formatted (indented) JSON
	data, err := json.MarshalIndent(clientData, "", "    ") // 4-space indentation
	if err != nil {
		return err
	}

	return os.WriteFile(clientDataFile, data, 0644)
}

// FavouritesHandler handles adding or removing favourites.
func favouritesHandler(w http.ResponseWriter, r *http.Request) {
	clientID := r.URL.Query().Get("client_id")
	if clientID == "" {
		http.Error(w, "client_id is required", http.StatusBadRequest)
		return
	}

	directory := r.URL.Query().Get("directory")
	if directory == "" {
		directory = "."
	}

	// Read existing favourites data
	clientData, err := readData(clientID, "favourites")
	if err != nil {
		log.Error().Str("function", "favouritesHandler").Msg(fmt.Sprintf("readData failed for favourites %s: %v\n", clientID, err))
		// http.Error(w, "Failed to load favourites", http.StatusInternalServerError)
		// return
	}

	if clientData.Favourites == nil {
		clientData.Favourites = []string{}
	}

	// Handle adding or removing favourite
	path := r.URL.Path
	if path == "/add_favourite" {
		if !contains(clientData.Favourites, directory) {
			clientData.Favourites = append(clientData.Favourites, directory)
		}
	} else if path == "/remove_favourite" {
		clientData.Favourites = remove(clientData.Favourites, directory)
	} else {
		http.Error(w, "Invalid endpoint", http.StatusBadRequest)
		return
	}

	// Write updated data back to the file
	if err := writeData(clientID, "favourites", clientData); err != nil {
		log.Error().Str("function", "favouritesHandler").Msg(fmt.Sprintf("writeData failed for favourites %s: %v\n", clientID, err))
		http.Error(w, "Failed to save favourites", http.StatusInternalServerError)
		return
	}

	// Respond with success
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"result": "ok"})
}

// Helper function to check if a slice contains a specific item
func contains(slice []string, item string) bool {
	for _, a := range slice {
		if a == item {
			return true
		}
	}
	return false
}

// Helper function to remove an item from a slice
func remove(slice []string, item string) []string {
	for i, a := range slice {
		if a == item {
			return append(slice[:i], slice[i+1:]...)
		}
	}
	return slice
}

func radioHistoryHandler(w http.ResponseWriter, r *http.Request) {
	clientID := r.URL.Query().Get("client_id")
	if clientID == "" {
		http.Error(w, "client_id is required", http.StatusBadRequest)
		return
	}

	clientData, err := readData(clientID, "radio_history")
	if err != nil {
		log.Error().Str("function", "radioHistoryHandler").Msg(fmt.Sprintf("readData failed for radio_history %s: %v\n", clientID, err))
		json.NewEncoder(w).Encode(map[string]interface{}{
			"tree": []interface{}{},
			"info": map[string]interface{}{},
		})
		return
	}

	// Return the clientData in JSON format
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(clientData); err != nil {
		log.Error().Str("function", "radioHistoryHandler").Msg(fmt.Sprintf("Failed to encode radio history data for %s: %v\n", clientID, err))
		json.NewEncoder(w).Encode(map[string]interface{}{
			"tree": []interface{}{},
			"info": map[string]interface{}{},
		})
		return
	}
}

func isHTTP(s string) bool {
	return strings.HasPrefix(s, "http:")
}

func formatPlaytime(playtime int) string {
	hours := playtime / 3600
	minutes := (playtime % 3600) / 60
	seconds := playtime % 60
	var playhours string
	if playtime < 3600 {
		// Omit the hour if it's less than an hour
		playhours = fmt.Sprintf("%v:%v", minutes, seconds)
	} else {
		// Include the hour
		playhours = fmt.Sprintf("%v:%v:%v", hours, minutes, seconds)
	}
	return playhours
}

func capitalizeFirstLetter(s string) string {
	if len(s) == 0 {
		return s
	}
	// Capitalize the first letter and append the rest of the string
	return strings.ToUpper(string(s[0])) + s[1:]
}

func dataHandler(w http.ResponseWriter, r *http.Request) {
	clientDataTree := map[string]interface{}{
		"tree": []interface{}{},
		"info": map[string]interface{}{},
	}

	clientID := r.URL.Query().Get("client_id")
	dataPath := r.URL.Path[1:]

	log.Debug().Str("function", "dataHandler").Msg(fmt.Sprintf("%v - %v", clientID, dataPath))

	// Read the data based on the path (history, randomset, etc.)
	ClientData, err := readData(clientID, dataPath)
	if err != nil {
		log.Error().Str("function", "dataHandler").Msg(fmt.Sprintf("readData failed %s: %v\n", clientID, err))
	}

	// Function to process the data for any string slice (History, Randomset, etc.)
	processDirectories := func(directories []string) []FileInfo {
		var fileInfos []FileInfo
		err := withRequestMPDClient(r, "default", func(mpdClient *mpd.Client) error {
			for _, directory := range directories {
				log.Debug().Str("function", "dataHandler").Msg(fmt.Sprintf("processing %v", directory))
				directoryStr := directory

				// If it's not a root or HTTP directory
				if directoryStr != "/" && !isHTTP(directoryStr) {
					count, countErr := mpdClient.Count("base", directoryStr)
					if countErr != nil {
						log.Debug().Str("function", "dataHandler").Msg(fmt.Sprintf("Could not get count for %s: %v\n", directoryStr, countErr))
						continue
					}
					seconds, _ := strconv.Atoi(count[1])

					fileInfo := FileInfo{
						Directory: directoryStr,
						Count: map[string]interface{}{
							"playhours": formatPlaytime(seconds),
							"playtime":  count[1],
							"songs":     count[0],
						},
					}
					fileInfos = append(fileInfos, fileInfo)
				} else if isHTTP(directoryStr) {
					// Handle HTTP directory
					fileInfo := FileInfo{
						Directory: directoryStr,
						Stream:    directoryStr,
					}
					fileInfos = append(fileInfos, fileInfo)
				}
			}
			return nil
		})
		if err != nil {
			log.Debug().Str("function", "dataHandler").Msg(fmt.Sprintf("Could not use MPD client: %v\n", err))
		}

		// Reverse the fileInfos slice
		for i, j := 0, len(fileInfos)-1; i < j; i, j = i+1, j-1 {
			fileInfos[i], fileInfos[j] = fileInfos[j], fileInfos[i]
		}
		return fileInfos
	}

	// Process different fields in ClientData
	var fileInfos []FileInfo

	// Check if History has data and process it
	if len(ClientData.History) > 0 {
		fileInfos = append(fileInfos, processDirectories(ClientData.History)...)
	}

	if dataPath == "randomset" && len(ClientData.Randomset) == 0 {
		generateRandomSet(w, r)
		dataHandler(w, r)
		return
	}

	// Check if Randomset has data and process it
	if len(ClientData.Randomset) > 0 {
		fileInfos = append(fileInfos, processDirectories(ClientData.Randomset)...)
	}

	// Check if Favourites has data and process it
	if len(ClientData.Favourites) > 0 {
		fileInfos = append(fileInfos, processDirectories(ClientData.Favourites)...)
	}

	// Assign the processed fileInfos to the tree
	clientDataTree["tree"] = fileInfos

	// Write the response
	json.NewEncoder(w).Encode(clientDataTree)
}

type RadioStation struct {
	Name    string `json:"name"`
	Favicon string `json:"favicon"`
	Bitrate int    `json:"bitrate"`
	UUID    string `json:"stationuuid"`
	Url     string `json:"url"`
}

type Content struct {
	Tree []RadioStation `json:"tree"`
}

func searchRadioHandler(w http.ResponseWriter, r *http.Request) {
	content := Content{Tree: []RadioStation{}}
	pattern := r.URL.Query().Get("pattern")

	if len(pattern) < 3 {
		json.NewEncoder(w).Encode(content)
		return
	}

	client := &http.Client{Timeout: 10 * time.Second}
	query := url.Values{"name": {pattern}, "name_exact": {"false"}}
	searchURL := "https://de1.api.radio-browser.info/json/stations/search?" + query.Encode()

	req, err := http.NewRequest("GET", searchURL, nil)
	if err != nil {
		log.Error().Str("function", "searchRadioHandler").Msg(fmt.Sprintf("Error creating request: %v", err))
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	resp, err := client.Do(req)
	if err != nil {
		log.Debug().Str("function", "").Msg(fmt.Sprintf("Error making request to Radio Browser API: %v", err))
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		log.Error().Str("function", "searchRadioHandler").Msg(fmt.Sprintf("API responded with status code: %v", resp.StatusCode))
		http.Error(w, "Failed to fetch radio stations", http.StatusBadRequest)
		return
	}
	log.Debug().Str("function", "searchRadioHandler").Msg(fmt.Sprintf("radio stations: %s", resp.Body))
	var stations []RadioStation
	if err := json.NewDecoder(resp.Body).Decode(&stations); err != nil {
		log.Error().Str("function", "searchRadioHandler").Msg(fmt.Sprintf("Error decoding response: %v", err))
		http.Error(w, "Failed to process response", http.StatusInternalServerError)
		return
	}

	// Filter and modify stations as necessary
	for _, station := range stations {
		if station.Name != "" && (station.Bitrate > 60 || station.Bitrate == 0) {
			if station.Favicon == "" {
				station.Favicon = "assets/radio.png"
			}
			content.Tree = append(content.Tree, station)
		}
	}

	// Return the content as JSON
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(content)
}

func removeHistoryHandler(w http.ResponseWriter, r *http.Request) {
	// Get the 'playable' parameter from the URL query or fall back to 'url'
	playable := r.URL.Query().Get("directory")
	if playable == "" {
		playable = r.URL.Query().Get("url")
	}
	stationuuid := r.URL.Query().Get("stationuuid")
	if r.URL.Query().Get("directory") == "" && stationuuid == "" {
		http.Error(w, "directory or stationuuid is required", http.StatusBadRequest)
		return
	}
	var history string

	// Select radio or folder history.
	if stationuuid != "" {
		history = "radio_history"
	} else {
		history = "history"
	}

	clientID := r.URL.Query().Get("client_id")
	if clientID == "" {
		clientID = "guest"
	}

	log.Debug().Str("function", "removeHistoryHandler").Msg(fmt.Sprintf("need to deal with history=%v", history))

	// Read the client history
	clientHistory, err := readData(clientID, history)
	if err != nil {
		http.Error(w, "Failed to read client history", http.StatusInternalServerError)
		log.Debug().Str("function", "").Msg(fmt.Sprintf("Failed to read client history: %v", err))
		return
	}

	log.Debug().Str("function", "removeHistoryHandler").Msg(fmt.Sprintf("read history=%v playable=%v", clientHistory, playable))

	// Remove the playable from the specific history type slice
	if playable != "" {
		if history == "radio_history" && len(clientHistory.RadioHistory) > 0 {
			clientHistory.RadioHistory = removeItem(clientHistory.RadioHistory, stationuuid)
			delete(clientHistory.Stations, stationuuid)
		} else if history == "history" && len(clientHistory.History) > 0 {
			clientHistory.History = removeItem(clientHistory.History, playable)
		}
	}

	// Write back the updated history
	err = writeData(clientID, history, clientHistory)
	if err != nil {
		http.Error(w, "Failed to write updated history", http.StatusInternalServerError)
		log.Error().Str("function", "removeHistoryHandler").Msg(fmt.Sprintf("Failed to write updated history: %v", err))
		return
	}

	// Respond with success
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"result": "ok"})
}

// Helper function to remove an item from a slice (returns a new slice)
func removeItem(slice []string, item string) []string {
	newSlice := []string{}
	for _, v := range slice {
		if v != item {
			newSlice = append(newSlice, v)
		}
	}
	return newSlice
}

func mpdProxyHandler(w http.ResponseWriter, r *http.Request) {
	if err := interruptStartupSoundRequest(r); err != nil {
		http.Error(w, "Could not finish startup sound cleanup", http.StatusServiceUnavailable)
		return
	}
	if routeSpotifyCommand(w, r) {
		return
	}
	var content map[string]interface{} = make(map[string]interface{})
	var err error
	log.Debug().Str("function", "mpdProxyHandler").Msg(fmt.Sprintf("mpdProxyHandler url: %v", r.URL.Path))
	err = withRequestMPDClient(r, "default", func(mpdClient *mpd.Client) (closureErr error) {
		// Retain completed and skipped tracks, including queues created before
		// consume mode was disabled in Audioloader.
		switch r.URL.Path {
		case "/play", "/playpause", "/next", "/prev", "/queue_play":
			if err := mpdClient.Consume(false); err != nil {
				return err
			}
		}
		switch r.URL.Path {
		case "/play":
			if err := prepareLocalPlayback(r); err != nil {
				return err
			}
			err = mpdClient.Play(-1)
			content["message"] = "Playing"
		case "/pause":
			err = mpdClient.Pause(true)
			content["message"] = "Paused"
		case "/playpause":
			status, err := mpdClient.Status()
			if err != nil {
				http.Error(w, "Failed to get status", http.StatusInternalServerError)
				return errResponseSent
			}
			if status["state"] != "play" {
				if err := prepareLocalPlayback(r); err != nil {
					return err
				}
				err = mpdClient.Play(-1)
				content["message"] = "Playing"
			} else {
				err = mpdClient.Pause(true)
				content["message"] = "Paused"
			}
		case "/seek":
			position, err := parseSeekPosition(r.URL.Query().Get("position"))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return errResponseSent
			}
			status, err := mpdClient.Status()
			if err != nil {
				return err
			}
			if status["state"] != "play" && status["state"] != "pause" {
				http.Error(w, errSeekUnavailable.Error(), http.StatusConflict)
				return errResponseSent
			}
			if expected := r.URL.Query().Get("track_id"); expected != "" && expected != status["songid"] {
				http.Error(w, errSeekTrackChanged.Error(), http.StatusConflict)
				return errResponseSent
			}
			song, err := mpdClient.CurrentSong()
			if err != nil {
				return err
			}
			if expected := r.URL.Query().Get("file"); expected != "" && expected != song["file"] {
				http.Error(w, errSeekTrackChanged.Error(), http.StatusConflict)
				return errResponseSent
			}
			duration, _ := strconv.ParseFloat(status["duration"], 64)
			if duration <= 0 {
				duration, _ = strconv.ParseFloat(song["duration"], 64)
			}
			if duration <= 0 {
				http.Error(w, errSeekUnavailable.Error(), http.StatusConflict)
				return errResponseSent
			}
			if position > duration {
				position = duration
			}
			id, err := strconv.Atoi(status["songid"])
			if err != nil {
				return err
			}
			if err := mpdClient.SeekSongID(id, time.Duration(position*float64(time.Second))); err != nil {
				return err
			}
			content["message"] = "Seeked"
			content["elapsed"] = position
		case "/next":
			err = mpdClient.Next()
			content["message"] = "Next track"
		case "/prev":
			status, err := mpdClient.Status()
			if err != nil {
				return err
			}
			elapsedText := status["elapsed"]
			if elapsedText == "" {
				elapsedText = strings.SplitN(status["time"], ":", 2)[0]
			}
			elapsed, _ := strconv.ParseFloat(elapsedText, 64)
			if elapsed > 5 || status["song"] == "0" {
				id, err := strconv.Atoi(status["songid"])
				if err != nil {
					return fmt.Errorf("invalid current track ID: %w", err)
				}
				if err := mpdClient.SeekSongID(id, 0); err != nil {
					return err
				}
				content["message"] = "Restarted current track"
				return nil
			}
			if status["song"] == "" {
				content["message"] = "No previous track"
				return nil
			}
			if err := mpdClient.Previous(); err != nil {
				return err
			}
			content["message"] = "Previous track"
		case "/queue_add":
			directory := r.URL.Query().Get("directory")
			if !validLibraryFile(directory) {
				http.Error(w, "Invalid directory", http.StatusBadRequest)
				return errResponseSent
			}
			if err := mpdClient.Add(path.Clean(directory)); err != nil {
				return err
			}
			content["message"] = "Folder added to queue"
		case "/queue":
			entries, err := mpdClient.PlaylistInfo(-1, -1)
			if err != nil {
				http.Error(w, "Failed to read queue", http.StatusInternalServerError)
				return errResponseSent
			}
			status, _ := mpdClient.Status()
			queue := make([]map[string]interface{}, 0, len(entries))
			radioNames := radioNamesForRequest(r)
			for _, e := range entries {
				duration, _ := strconv.ParseFloat(e["duration"], 64)
				title, artist, album := e["Title"], e["Artist"], e["Album"]
				if name := radioDisplayName(radioNames, e); name != "" {
					title, artist, album = name, "", ""
				}
				queue = append(queue, map[string]interface{}{
					"id": e["Id"], "pos": e["Pos"], "file": e["file"], "title": title,
					"artist": artist, "album": album, "duration": duration,
				})
			}
			content["queue"] = queue
			content["current_id"] = status["songid"]
		case "/queue_play":
			id, convErr := strconv.Atoi(r.URL.Query().Get("id"))
			if convErr != nil {
				http.Error(w, "Invalid id", http.StatusBadRequest)
				return errResponseSent
			}
			if err := prepareLocalPlayback(r); err != nil {
				return err
			}
			err = mpdClient.PlayID(id)
			content["message"] = "Playing"
		case "/queue_remove":
			id, convErr := strconv.Atoi(r.URL.Query().Get("id"))
			if convErr != nil {
				http.Error(w, "Invalid id", http.StatusBadRequest)
				return errResponseSent
			}
			err = mpdClient.DeleteID(id)
			content["message"] = "Removed"
		case "/volume":
			volume, convErr := strconv.Atoi(r.URL.Query().Get("value"))
			if convErr != nil || volume < 0 || volume > 100 {
				http.Error(w, "Invalid volume (0-100)", http.StatusBadRequest)
				return errResponseSent
			}
			err = mpdClient.SetVolume(volume)
			content["message"] = "Volume set"
			content["volume"] = volume
		case "/queue_clear":
			// Keep the track that is playing; with nothing playing, empty the queue.
			status, _ := mpdClient.Status()
			if status["state"] == "stop" || status["songid"] == "" {
				err = mpdClient.Clear()
			} else {
				entries, listErr := mpdClient.PlaylistInfo(-1, -1)
				if listErr != nil {
					http.Error(w, "Failed to read queue", http.StatusInternalServerError)
					return errResponseSent
				}
				for _, e := range entries {
					if e["Id"] == status["songid"] {
						continue
					}
					if id, convErr := strconv.Atoi(e["Id"]); convErr == nil {
						mpdClient.DeleteID(id)
					}
				}
			}
			content["message"] = "Queue cleared"
		case "/stop":
			if err := mpdClient.Stop(); err != nil {
				return err
			}
			content["message"] = "Stopped"
		case "/status":
			status, err := mpdClient.Status()
			if err != nil {
				http.Error(w, "Failed to get status", http.StatusInternalServerError)
				return errResponseSent
			}
			content["status"] = status
		case "/listfiles":
			directory := r.URL.Query().Get("directory")
			if directory == "" {
				directory = "."
			}
			files, err := mpdClient.ListInfo(directory)
			if err != nil {
				http.Error(w, "Failed to list files", http.StatusInternalServerError)
				return errResponseSent
			}
			content["tree"] = files
		case "/lsinfo":
			directory := r.URL.Query().Get("directory")
			if directory == "" {
				directory = "."
			}
			info, err := mpdClient.ListInfo(directory)
			if err != nil {
				http.Error(w, "Failed to get lsinfo", http.StatusInternalServerError)
				return errResponseSent
			}
			content["tree"] = info

		case "/search":
			pattern := r.URL.Query().Get("pattern")
			if pattern == "" {
				pattern = "ugar"
			}
			searchResult, err := mpdClient.Search("any", pattern)
			if err != nil {
				http.Error(w, "Failed to search", http.StatusInternalServerError)
				return errResponseSent
			}

			var fileInfos []FileInfo
			for _, fileRecord := range searchResult {
				file := fileRecord["file"]
				fileInfo := FileInfo{
					LastModified: fileRecord["last-modified"],
					Artist:       fileRecord["artist"],
					Album:        fileRecord["album"],
					File:         file,
					Format:       fileRecord["format"],
					// Add additional fields here
					Duration: fileRecord["duration"],
					Genre:    fileRecord["genre"],
					Codec:    fileRecord["codec"],
					Track:    fileRecord["track"],
					Date:     fileRecord["date"],
					Title:    fileRecord["title"],
				}
				fileInfos = append(fileInfos, fileInfo)
			}

			// Get directories from search results
			resultDirectories := make(map[string]bool)
			for _, elem := range searchResult {
				file := elem["file"]
				resultDirectories[filepath.Dir(file)] = true
			}

			// Add directories to fileInfos
			for directory := range resultDirectories {

				subDirCount, err := mpdClient.Count("base", directory)
				log.Debug().Str("function", "").Msg(fmt.Sprintf("subDirCount: %v", subDirCount))
				if err != nil {
					http.Error(w, "Failed to count", http.StatusInternalServerError)
					return errResponseSent
				}
				seconds, err := strconv.Atoi(subDirCount[1])
				if err != nil {
					http.Error(w, "Failed to parse count", http.StatusInternalServerError)
					return errResponseSent
				}
				duration := time.Duration(seconds) * time.Second
				hours := fmt.Sprintf("%d", int(duration.Hours()))
				minutes := fmt.Sprintf("%02d", int(duration.Minutes())%60)
				secondsStr := fmt.Sprintf("%02d", int(duration.Seconds())%60)
				playhours := fmt.Sprintf("%s:%s:%s", hours, minutes, secondsStr)

				fileInfo := FileInfo{
					Directory: directory,
					Count: map[string]interface{}{
						"playhours": playhours,
						"playtime":  subDirCount[1],
						"songs":     subDirCount[0],
					},
				}
				fileInfos = append(fileInfos, fileInfo)
			}

			content["tree"] = fileInfos

		case "/ls":
			directory := r.URL.Query().Get("directory")
			if directory == "" {
				directory = "/"
			}
			if directory == "." {
				directory = "/"
			}
			listFiles, err := mpdClient.ListInfo(directory)
			if err != nil {
				log.Debug().Str("function", "").Msg(fmt.Sprintf("%v", err))
				http.Error(w, "Failed to list files", http.StatusInternalServerError)
				return errResponseSent
			}

			lsInfo := listFiles

			var count []string

			if directory != "/" {
				count, err = mpdClient.Count("base", directory)
			} else {
				count, err = mpdClient.Count("modified-since", "0")
			}
			log.Debug().Str("function", "mpdProxyHandler:ls").Msg(fmt.Sprintf("count: %v", count))

			musicFiles := make(map[string]bool)
			for _, file := range lsInfo {
				file := file["file"]
				musicFiles[filepath.Base(file)] = true
			}
			for _, fileRecord := range listFiles {
				file := fileRecord["file"]
				if _, ok := musicFiles[filepath.Base(file)]; !ok {
					fileRecord["file"] = directory + "/" + file
					lsInfo = append(lsInfo, fileRecord)
				}
			}
			log.Debug().Str("function", "mpdProxyHandler:ls").Msg(fmt.Sprintf("lsinfo: %v", lsInfo))

			// Adjusting the info structure
			info := map[string]string{
				"playtime": count[1],
				"songs":    count[0],
			}
			content["info"] = info

			// Adjusting the tree structure
			var fileInfos []FileInfo
			log.Debug().Str("function", "mpdProxyHandler:ls").Msg(fmt.Sprintf("iterating lsinfo"))
			for _, name := range lsInfo {
				log.Debug().Str("function", "").Msg(fmt.Sprintf("name: %v", name))
				dir := name["directory"]
				if dir == "" {
					fileInfo := FileInfo{
						LastModified: name["last-modified"],
						Artist:       name["artist"],
						Album:        name["album"],
						File:         name["file"],
						Format:       name["format"],
						// Add additional fields here
						Duration: name["duration"],
						Genre:    name["genre"],
						Codec:    name["codec"],
						Track:    name["track"],
						Date:     name["date"],
						Title:    name["title"],
					}
					fileInfos = append(fileInfos, fileInfo)
					continue
				}
				subDir := dir

				subDirCount, err := mpdClient.Count("base", dir)
				log.Debug().Str("function", "").Msg(fmt.Sprintf("subDirCount: %v", subDirCount))
				seconds, err := strconv.Atoi(subDirCount[1])
				if err != nil {
					http.Error(w, "Failed to parse count", http.StatusInternalServerError)
					return errResponseSent
				}
				duration := time.Duration(seconds) * time.Second
				hours := fmt.Sprintf("%d", int(duration.Hours()))
				minutes := fmt.Sprintf("%02d", int(duration.Minutes())%60)
				secondsStr := fmt.Sprintf("%02d", int(duration.Seconds())%60)

				var playhours string
				if hours == "00" {
					// Omit the hour if it's less than an hour
					playhours = fmt.Sprintf("%s:%s", minutes, secondsStr)
				} else {
					// Include the hour
					playhours = fmt.Sprintf("%s:%s:%s", hours, minutes, secondsStr)
				}

				fileInfo := FileInfo{
					Directory:    subDir,
					LastModified: name["last-modified"],
					Count: map[string]interface{}{
						"playhours": playhours,
						"playtime":  subDirCount[1],
						"songs":     subDirCount[0],
					},
					Artist: name["artist"],
					Album:  name["album"],
					File:   name["file"],
					Format: name["format"],
					// Add additional fields here
					Duration: name["duration"],
					Genre:    name["genre"],
					Codec:    name["codec"],
					Track:    name["track"],
					Date:     name["date"],
					Title:    name["title"],
				}
				fileInfos = append(fileInfos, fileInfo)
			}

			log.Debug().Str("function", "mpdProxyHandler:ls").Msg(fmt.Sprintf("fileInfos: %v", fileInfos))
			content["tree"] = fileInfos

		case "/play_file":
			file := r.URL.Query().Get("file")
			if !validLibraryFile(file) {
				http.Error(w, "Invalid file", http.StatusBadRequest)
				return errResponseSent
			}
			file = path.Clean(file)
			// Confirm the clicked track exists before changing playback or the queue.
			info, err := mpdClient.ListInfo(file)
			found := false
			for _, entry := range info {
				found = found || entry["file"] == file
			}
			if err != nil || !found {
				http.Error(w, "File not found in library", http.StatusNotFound)
				return errResponseSent
			}
			if err := prepareLocalPlayback(r); err != nil {
				return err
			}
			if err := mpdClient.Clear(); err != nil {
				return err
			}
			if err := mpdClient.Consume(false); err != nil {
				return err
			}
			if err := mpdClient.Add(path.Dir(file)); err != nil {
				return err
			}
			entries, err := mpdClient.PlaylistInfo(-1, -1)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if entry["file"] == file {
					id, err := strconv.Atoi(entry["Id"])
					if err != nil {
						return fmt.Errorf("invalid queued track ID: %w", err)
					}
					if err := mpdClient.PlayID(id); err != nil {
						return err
					}
					content["message"] = "Playing folder from selected track"
					return nil
				}
			}
			return fmt.Errorf("selected track was not added to the queue")

		case "/addplay":
			if file := r.URL.Query().Get("file"); file != "" {
				// Single library file: append to the queue and make sure it plays (no history).
				if !validLibraryFile(file) {
					http.Error(w, "Invalid file", http.StatusBadRequest)
					return errResponseSent
				}
				if err := prepareLocalPlayback(r); err != nil {
					return err
				}
				if err := mpdClient.Consume(false); err != nil {
					return err
				}
				if err := mpdClient.Add(file); err != nil {
					log.Debug().Str("function", "mpdProxyHandler:addplay").Msg(fmt.Sprintf("add file failed: %v", err))
					http.Error(w, "File not found in library", http.StatusNotFound)
					return errResponseSent
				}
				if err := mpdClient.Play(-1); err != nil {
					return err
				}
				content["message"] = "Enqueued"
				return nil
			}
			playable := r.URL.Query().Get("directory")
			if playable == "" {
				playable = r.URL.Query().Get("url")
			}
			url := r.URL.Query().Get("url")
			stationUUID := r.URL.Query().Get("stationuuid")
			name := r.URL.Query().Get("name")
			name = strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(name))
			favicon := r.URL.Query().Get("favicon")

			if err := prepareLocalPlayback(r); err != nil {
				return err
			}
			if err := mpdClient.Consume(false); err != nil {
				return err
			}

			if r.URL.Query().Get("directory") != "" || url != "" {
				// Folder playback and direct radio streams replace the queue,
				// including the current track, so the new selection starts now.
				if err := mpdClient.Clear(); err != nil {
					return err
				}
			}

			if url != "" && name != "" {
				id, err := mpdClient.AddID(playable, -1)
				if err != nil {
					return err
				}
				for _, tag := range []string{"Name", "Title"} {
					if err := mpdClient.Command("addtagid %d %s %s", id, tag, name).OK(); err != nil {
						return err
					}
				}
				if err := rememberRadioName(r, playable, name, favicon); err != nil {
					return err
				}
			} else if playable != "" {
				log.Debug().Str("function", "mpdProxyHandler:addplay").Msg(fmt.Sprintf("Playable: %v", playable))
				if err := mpdClient.Add(playable); err != nil {
					return err
				}
			}

			if err := mpdClient.Play(-1); err != nil {
				return err
			}

			// Manage history
			clientID := r.URL.Query().Get("client_id")
			if r.URL.Query().Get("directory") != "" && clientID != "" {
				log.Debug().Str("function", "mpdProxyHandler:addplay").Msg(fmt.Sprintf("writing history: %v", playable))
				ClientData, err := readData(clientID, "history")
				if err != nil {
					log.Error().Str("function", "mpdProxyHandler:addplay").Msg(fmt.Sprintf("%v", err))
				}

				// Check if 'playable' exists in the client history
				for i, item := range ClientData.History {
					if item == playable {
						// Remove the item from history
						ClientData.History = append(ClientData.History[:i], ClientData.History[i+1:]...)
						break
					}
				}

				ClientData.History = append(ClientData.History, playable)

				// Limit the history to the last 50 items
				if len(ClientData.History) > 50 {
					ClientData.History = ClientData.History[len(ClientData.History)-50:]
				}

				ClientDataFile := filepath.Join(clientDB, fmt.Sprintf("%s.history.json", clientID))

				// Validate the client ID and file path
				re := regexp.MustCompile(`[^A-Za-z0-9_\-\.]`)
				if clientID != "" && filepath.HasPrefix(ClientDataFile, clientDB) && re.MatchString(ClientDataFile) {
					// Write the updated history back to the file
					file, err := os.Create(ClientDataFile)
					if err != nil {
						http.Error(w, "Unable to write file", http.StatusInternalServerError)
						return errResponseSent
					}
					defer file.Close()

					// Write JSON data to file
					encoder := json.NewEncoder(file)
					if err := encoder.Encode(ClientData); err != nil {
						http.Error(w, "Failed to write JSON data", http.StatusInternalServerError)
						return errResponseSent
					}
				}

			}
			if url != "" && playable != "" && clientID != "" {
				log.Debug().Str("function", "mpdProxyHandler:addplay").Msg(fmt.Sprintf("writing radio_history: %v", playable))

				clientData, err := readData(clientID, "radio_history")
				if err != nil {
					clientData = ClientData{
						RadioHistory: []string{},
						Stations:     map[string]StationData{},
					}
				}

				// Ensure 'stations' exists in client data
				if clientData.Stations == nil {
					clientData.Stations = make(map[string]StationData)
				}

				// Update radio history
				// Remove the stationUUID from the history if it exists
				for i, uuid := range clientData.RadioHistory {
					if uuid == stationUUID {
						clientData.RadioHistory = append(clientData.RadioHistory[:i], clientData.RadioHistory[i+1:]...)
						break
					}
				}

				// Append the stationUUID to the history and trim history to last 12 entries
				clientData.RadioHistory = append(clientData.RadioHistory, stationUUID)
				if len(clientData.RadioHistory) > 12 {
					clientData.RadioHistory = clientData.RadioHistory[len(clientData.RadioHistory)-12:]
				}

				// Update stations information
				clientData.Stations[stationUUID] = StationData{
					URL:         playable,
					StationUUID: stationUUID,
					Name:        name,
					Favicon:     favicon,
				}
				// Write the updated data back to the file
				if err := writeData(clientID, "radio_history", clientData); err != nil {
					log.Error().Str("function", "mpdProxyHandler:addplay").Msg(fmt.Sprintf("Failed to write radio history for %s: %v", clientID, err))
					http.Error(w, "Failed to update radio history", http.StatusInternalServerError)
					return errResponseSent
				}
			}

		default:
			http.Error(w, "Not Found", http.StatusNotFound)
			return errResponseSent
		}

		return nil
	})

	if err != nil {
		if errors.Is(err, errResponseSent) {
			return
		}
		http.Error(w, fmt.Sprintf("Failed to execute command: %v", err), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(content)
}

func processCurrentSong(currentsong map[string]interface{}) map[string]interface{} {
	// Initialize states
	states := []string{"play", "pause", "stop"}
	for _, state := range states {
		currentsong[state] = false
		if currentsong["state"] == state {
			currentsong[state] = true
		}
	}

	// Set title and display titles
	if currentsong["Title"] == "" || currentsong["Title"] == nil {
		currentsong["title"] = currentsong["file"]
		currentsong["display_title"] = currentsong["file"]
		currentsong["display_title_top"] = currentsong["Name"]
	} else {
		titleElements := []string{}
		if track, ok := currentsong["Track"].(string); ok {
			titleElements = append(titleElements, track)
		}
		if title, ok := currentsong["Title"].(string); ok {
			titleElements = append(titleElements, title)
		}

		albumElements := []string{}
		if artist, ok := currentsong["Artist"].(string); ok {
			albumElements = append(albumElements, artist)
		}
		if album, ok := currentsong["Album"].(string); ok {
			albumElements = append(albumElements, album)
		}

		currentsong["display_title"] = strings.Join(titleElements, " - ")
		currentsong["display_title_top"] = strings.Join(albumElements, " - ")
	}

	// The chosen station label takes priority over changing stream song tags.
	if name, ok := currentsong["radio_name"].(string); ok && name != "" {
		currentsong["title"] = name
		currentsong["display_title"] = name
		currentsong["display_title_top"] = currentsong["file"]
	}

	// Set active state
	currentsong["active"] = false
	if state, ok := currentsong["state"].(string); ok {
		if state == "play" || state == "pause" {
			currentsong["active"] = true
		}
	}

	// Stopping keeps the selected track's metadata. Use the empty-state title
	// only when there is no track title or file to display.
	displayTitle, _ := currentsong["display_title"].(string)
	if !currentsong["active"].(bool) && displayTitle == "" {
		currentsong["title"] = "not playing"
		currentsong["display_title"] = "not playing"
	}

	// Set next state and title
	if state, ok := currentsong["state"].(string); ok {
		if state == "play" {
			currentsong["next_state"] = "pause"
			currentsong["next_title"] = "playing ➙ pause"
			currentsong["next_icon"] = "pause_circle_outline"
		} else if state == "pause" {
			currentsong["next_state"] = "play"
			currentsong["next_title"] = "paused ➙ play"
			currentsong["next_icon"] = "play_circle_outline"
		}
	}

	return currentsong
}

func pollCurrentSongHandler(w http.ResponseWriter, r *http.Request) {
	var err error
	var spotifyChanges <-chan struct{}
	if spotify.matches(r) {
		spotifyChanges = spotify.changes()
	}
	clientKey := pollClientKey(r)

	if !tryAcquireClientPoll(clientKey) {
		atomic.AddUint64(&pollRejectedDuplicate, 1)
		log.Debug().Str("function", "pollCurrentSongHandler").Str("client", clientKey).Msg("Duplicate poll request detected; returning immediate state")
		currentSongHandler(w, r)
		return
	}
	defer releaseClientPoll(clientKey)

	if !tryAcquirePollSlot() {
		atomic.AddUint64(&pollRejectedCapacity, 1)
		log.Warn().Str("function", "pollCurrentSongHandler").Int("poll_slot_capacity", cap(pollSlots)).Msg("Poll capacity reached; returning immediate state")
		currentSongHandler(w, r)
		return
	}
	defer releasePollSlot()

	total := atomic.AddUint64(&pollTotalRequests, 1)
	active := atomic.AddInt64(&pollActiveRequests, 1)
	defer atomic.AddInt64(&pollActiveRequests, -1)

	log.Debug().
		Str("function", "pollCurrentSongHandler").
		Uint64("poll_total_requests", total).
		Int64("poll_active_requests", active).
		Msg("Starting poll request")
	maybeLogPollMetricsSnapshot()

	selected := false
	if spotify.matches(r) {
		_, selected = spotify.snapshot()
	}
	// A takeover may finish between the previous response and this poll's
	// subscription. Correct the browser's source before waiting for a new event.
	source := r.URL.Query().Get("source")
	if (source == "mpd" && selected) || (source == "spotify" && !selected) {
		currentSongHandler(w, r)
		return
	}
	if selected {
		// Spotify events do not produce MPD idle events, and Spotify playback
		// must remain observable even if MPD is temporarily unavailable.
		select {
		case <-spotifyChanges:
		case <-time.After(15 * time.Second):
		case <-r.Context().Done():
			return
		}
		currentSongHandler(w, r)
		return
	}

	// Use a dedicated network connection: closing it safely interrupts idle
	// when Spotify changes or the HTTP client disconnects.
	err = waitForMPDChange(r, spotifyChanges)
	if r.Context().Err() != nil {
		return
	}
	if err == nil {
		atomic.AddUint64(&pollIdleEvents, 1)
	} else if errors.Is(err, errMPDIdleTimeout) {
		atomic.AddUint64(&pollTimeouts, 1)
	} else if !errors.Is(err, errPlaybackChanged) {
		atomic.AddUint64(&pollErrors, 1)
		log.Debug().Err(err).Msg("Failed to wait for playback events")
	}

	currentSongHandler(w, r)
}

func currentSongHandler(w http.ResponseWriter, r *http.Request) {
	if spotify.respond(w, r) {
		return
	}
	var currentsong mpd.Attrs
	var status mpd.Attrs
	var outputs []mpd.Attrs
	err := withRequestMPDClient(r, "default", func(mpdClient *mpd.Client) error {
		var fetchErr error
		currentsong, fetchErr = mpdClient.CurrentSong()
		if fetchErr != nil {
			return fetchErr
		}

		outputs, fetchErr = mpdClient.ListOutputs()
		if fetchErr != nil {
			return fetchErr
		}

		status, fetchErr = mpdClient.Status()
		return fetchErr
	})
	// Stopping MPD during takeover can race the initial source check. Do not
	// publish the old stopped track if Spotify became selected while querying it.
	if spotify.respond(w, r) {
		return
	}
	if err != nil {
		http.Error(w, "Failed to query MPD", http.StatusInternalServerError)
		log.Debug().Str("function", "currentSongHandler").Msg(fmt.Sprintf("Failed to query MPD: %v", err))
		return
	}

	// Convert mpd.Attrs to map[string]interface{}
	currentsongMap := make(map[string]interface{})
	for k, v := range currentsong {
		currentsongMap[k] = v
	}
	for k, v := range status {
		currentsongMap[k] = v
	}

	// Add playback source and optional outputs.
	currentsongMap["source"] = "mpd"
	currentsongMap["outputs"] = outputs

	applyRadioMetadata(r, currentsong, currentsongMap)

	// Process current song
	currentsongMap = processCurrentSong(currentsongMap)

	// Get Snapcast clients data
	if getEnv("AL_SNAPCAST_HOST", "") != "" {
		snapcastClients, err := getSnapcastClientsData()
		if err != nil {
			log.Debug().Str("function", "pollCurrentSongHandler").Msg(fmt.Sprintf("Failed to get Snapcast clients: %v", err))
			// Handle the error appropriately, e.g., log it or return an error response
		} else {
			currentsongMap["snapcast_clients"] = snapcastClients
		}
	}

	// Return the content as JSON
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(currentsongMap); err != nil {
		http.Error(w, "Failed to encode JSON", http.StatusInternalServerError)
		log.Debug().Str("function", "currentSongHandler").Msg(fmt.Sprintf("Failed to encode JSON: %v", err))
	}
}

func countHandler(w http.ResponseWriter, r *http.Request) {
	// Get the directory from the request
	directory := r.URL.Query().Get("directory")
	if directory == "" {
		directory = "."
	}
	log.Debug().Str("function", "countHandler").Msg(fmt.Sprintf("Directory: %v", directory))

	var count []string
	err := withRequestMPDClient(r, "default", func(mpdClient *mpd.Client) error {
		var countErr error
		count, countErr = mpdClient.Count("base", directory)
		return countErr
	})
	if err != nil {
		http.Error(w, "Failed to get count", http.StatusInternalServerError)
		log.Debug().Str("function", "countHandler").Msg(fmt.Sprintf("Failed to get count: %v", err))
		return
	}
	log.Debug().Str("function", "countHandler").Msg(fmt.Sprintf("Count: %v", count))
	// Calculate the play hours

	seconds, err := strconv.Atoi(count[1])
	duration := time.Duration(seconds) * time.Second
	hours := int(duration.Hours())
	minutes := int(duration.Minutes()) % 60

	// Prepare the content to return
	content := map[string]interface{}{
		"playhours": fmt.Sprintf("%d:%02d", hours, minutes),
		"count":     count[0],
		"name":      directory,
	}

	// Return the content as JSON
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(content)
}

func toggleOutputHandler(w http.ResponseWriter, r *http.Request) {
	if err := interruptStartupSoundRequest(r); err != nil {
		http.Error(w, "Could not finish startup sound cleanup", http.StatusServiceUnavailable)
		return
	}
	outputID := r.URL.Query().Get("output")
	log.Debug().Str("function", "toggleOutputHandler").Msg(fmt.Sprintf("outputID: %v", outputID))

	var outputs []mpd.Attrs
	err := withRequestMPDClient(r, "default", func(mpdClient *mpd.Client) error {
		var actionErr error
		outputs, actionErr = mpdClient.ListOutputs()
		if actionErr != nil {
			return actionErr
		}
		log.Debug().Str("function", "toggleOutputHandler").Msg(fmt.Sprintf("outputs: %v", outputs))

		for _, output := range outputs {
			if output["outputid"] == outputID {
				outputInt, atoiErr := strconv.Atoi(outputID)
				if atoiErr != nil {
					return atoiErr
				}

				if output["outputenabled"] == "1" {
					actionErr = mpdClient.DisableOutput(outputInt)
				} else {
					actionErr = mpdClient.EnableOutput(outputInt)
				}
				if actionErr != nil {
					return actionErr
				}
				break
			}
		}

		outputs, actionErr = mpdClient.ListOutputs()
		if actionErr == nil {
			host, port, targetErr := requestMPDServer(r)
			if targetErr == nil && isLoopbackHost(host) && isLoopbackHost(mpdHost) && port == mpdPort {
				var localOutputs []mpdAudioOutput
				for _, output := range outputs {
					localOutputs = append(localOutputs, mpdAudioOutput{Name: output["outputname"], Plugin: output["plugin"], Enabled: output["outputenabled"] == "1"})
				}
				server := (&mpdAudioHandoff{host: host, port: port}).server()
				if err := rememberAudioOutputChoice(filepath.Join(clientDB, "audio-output-selection.json"), server, localOutputs); err != nil {
					log.Warn().Err(err).Msg("Could not save explicit audio output choice")
				}
			}
		}
		return actionErr
	})
	if err != nil {
		http.Error(w, "Failed to toggle/get outputs", http.StatusInternalServerError)
		log.Debug().Str("function", "toggleOutputHandler").Msg(fmt.Sprintf("Failed to toggle/get outputs: %v", err))
		return
	}

	// Return the outputs as JSON
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(outputs)
}

type SnapcastResponse struct {
	Result struct {
		Server struct {
			Groups []struct {
				Clients []struct {
					ID        string `json:"id"`
					Connected bool   `json:"connected"`
					Config    struct {
						Name   string `json:"name"`
						Volume struct {
							Muted bool `json:"muted"`
						} `json:"volume"`
					} `json:"config"`
					Host struct {
						Name string `json:"name"`
					} `json:"host"`
				} `json:"clients"`
			} `json:"groups"`
		} `json:"server"`
	} `json:"result"`
}

type FilteredClient struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	Muted     bool   `json:"muted"`
}

// getSnapcastClientsData is a helper function to get Snapcast client data.
func getSnapcastClientsData() ([]FilteredClient, error) {
	// Connect to Snapcast server
	log.Debug().Str("function", "getSnapcastClientsData").Msg(fmt.Sprintf("snapcastHost: %v", snapcastHost))
	conn, err := net.DialTimeout("tcp", snapcastHost+":1705", 3*time.Second)
	if err != nil {
		log.Debug().Str("function", "getSnapcastClientsData").Msg(fmt.Sprintf("Failed to connect to Snapcast server: %v", err))
		return nil, fmt.Errorf("failed to connect to Snapcast server: %w", err)
	}
	defer conn.Close()
	log.Debug().Str("function", "getSnapcastClientsData").Msg(fmt.Sprintf("connected: %v", snapcastHost))

	// Send JSON-RPC request
	sendData := "{\"id\":1, \"jsonrpc\":\"2.0\", \"method\":\"Server.GetStatus\"}\n\n"
	_, err = conn.Write([]byte(sendData))
	if err != nil {
		log.Debug().Str("function", "getSnapcastClientsData").Msg(fmt.Sprintf("Failed to send request to Snapcast server: %v", err))
		return nil, fmt.Errorf("failed to send request to Snapcast server: %w", err)
	}
	log.Debug().Str("function", "getSnapcastClientsData").Msg(fmt.Sprintf("request sent: %v", snapcastHost))

	// Read response
	reader := bufio.NewReader(conn)
	var response []byte
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if err.Error() == "EOF" {
				break
			}
			log.Debug().Str("function", "getSnapcastClientsData").Msg(fmt.Sprintf("Failed to read response from Snapcast server: %v", err))
			return nil, fmt.Errorf("failed to read response from Snapcast server: %w", err)
		}
		response = append(response, line...)
		if bytes.Contains(response, []byte("}\n")) || bytes.Contains(response, []byte("}")) {
			break
		}
	}

	// log.Debug().Str("function", "getSnapcastClientsData").Msg(fmt.Sprintf("Response received: %s", string(response)))

	// Parse JSON response
	var snapResponse SnapcastResponse
	err = json.Unmarshal(response, &snapResponse)
	if err != nil {
		log.Debug().Str("function", "getSnapcastClientsData").Msg(fmt.Sprintf("Failed to decode json response from Snapcast server: %v", err))
		return nil, fmt.Errorf("failed to decode json response from Snapcast server: %w", err)
	}

	// Extract relevant client information
	var clients []FilteredClient
	for _, group := range snapResponse.Result.Server.Groups {
		for _, client := range group.Clients {

			if !client.Connected {
				continue
			}

			name := client.Host.Name
			if cfgName := client.Config.Name; cfgName != "" {
				name = cfgName
			}

			clients = append(clients, FilteredClient{
				ID:        client.ID,
				Name:      name,
				Connected: client.Connected,
				Muted:     client.Config.Volume.Muted,
			})
		}
	}
	return clients, nil
}

func getSnapcastClientsHandler(w http.ResponseWriter, r *http.Request) {
	clients, err := getSnapcastClientsData()
	if err != nil {
		http.Error(w, "Failed to get Snapcast clients", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(clients)
}

func toggleSnapcastClientHandler(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	muted := r.URL.Query().Get("muted")

	log.Debug().Str("function", "toggleSnapcastClientHandler").Msg(fmt.Sprintf("id: %v muted: %v", id, muted))

	conn, err := net.DialTimeout("tcp", snapcastHost+":1705", 3*time.Second)
	if err != nil {
		log.Debug().Str("function", "toggleSnapcastClientHandler").Msg(fmt.Sprintf("Failed to connect to Snapcast server: %v", err))
		http.Error(w, "failed to connect to Snapcast server", http.StatusInternalServerError)
		return
	}
	defer conn.Close()
	log.Debug().Str("function", "toggleSnapcastClientHandler").Msg(fmt.Sprintf("connected: %v", snapcastHost))

	// Send JSON-RPC request
	sendData := "{\"id\":5, \"jsonrpc\":\"2.0\", \"method\":\"Client.SetVolume\", \"params\":{\"id\":\"" + id + "\", \"volume\":{\"muted\":" + muted + "}}}\n\n"
	_, err = conn.Write([]byte(sendData))
	if err != nil {
		log.Debug().Str("function", "toggleSnapcastClientHandler").Msg(fmt.Sprintf("Failed to send request to Snapcast server: %v", err))
		http.Error(w, "failed to send request to Snapcast server", http.StatusInternalServerError)
		return
	}
	log.Debug().Str("function", "toggleSnapcastClientHandler").Msg(fmt.Sprintf("request sent: %v", sendData))

	// Read response
	reader := bufio.NewReader(conn)
	var response []byte
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if err.Error() == "EOF" {
				break
			}
			log.Debug().Str("function", "toggleSnapcastClientHandler").Msg(fmt.Sprintf("Failed to read response from Snapcast server: %v", err))
			http.Error(w, "failed to read response from Snapcast server", http.StatusInternalServerError)
			return
		}
		response = append(response, line...)
		log.Debug().Str("function", "toggleSnapcastClientHandler").Msg(fmt.Sprintf("response line read: %v", line))

		if bytes.Contains(response, []byte("}\n")) || bytes.Contains(response, []byte("}")) {
			break
		}
	}

	var snapResponse SnapcastResponse
	err = json.Unmarshal(response, &snapResponse)
	if err != nil {
		log.Debug().Str("function", "getSnapcastClientsData").Msg(fmt.Sprintf("Failed to decode json response from Snapcast server: %v", err))
		http.Error(w, "failed to decode json response from Snapcast server", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(snapResponse)

}

func catchAllHandler(w http.ResponseWriter, r *http.Request) {
	// Redirect root path to /static/
	if r.URL.Path == "/" {
		http.Redirect(w, r, "/static/", http.StatusMovedPermanently)
		return
	}

	// Get the absolute path of the requested URL
	absPath := filepath.Join("./", r.URL.Path)

	// Check if the path is a file
	fileInfo, err := os.Stat(absPath)
	if err != nil || !fileInfo.Mode().IsRegular() {
		// If the path is not a file and does not end with a trailing slash, redirect to the path with a trailing slash
		if r.URL.Path[len(r.URL.Path)-1] != '/' {
			http.Redirect(w, r, r.URL.Path+"/", http.StatusMovedPermanently)
			return
		}

		// Serve the index.html template
		tmpl, err := template.ParseFiles("index.html")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		tmpl.Execute(w, r.URL.Query())
	} else {
		// If the path is a file, you can serve it directly or handle it as needed
		http.ServeFile(w, r, absPath)
	}
}

// validLibraryFile accepts only a relative path inside the MPD library: no URL schemes,
// no absolute paths, no ".." segments (MPD would otherwise open arbitrary URIs).
func validLibraryFile(file string) bool {
	if file == "" || strings.HasPrefix(file, "/") || strings.Contains(file, "://") || strings.ContainsAny(file, "\x00\n\r\\") {
		return false
	}
	for _, seg := range strings.Split(file, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}
