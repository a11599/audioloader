package main

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

var libraryRefreshMu sync.Mutex
var libraryRefreshPending = make(map[string]bool)

type libraryRefreshState struct {
	Running bool `json:"running"`
	JobID   int  `json:"job_id"`
}

func refreshJob(rows []string) int {
	for _, row := range rows {
		if value, ok := strings.CutPrefix(row, "updating_db: "); ok {
			id, _ := strconv.Atoi(value)
			if id > 0 {
				return id
			}
		}
	}
	return 0
}

// MPD exposes a current update job, but no scan percentage. Status must come
// directly from MPD, independently of the selected MPD/Spotify playback source.
func libraryRefreshHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Use GET for status or POST to refresh", http.StatusMethodNotAllowed)
		return
	}
	host, port, err := requestMPDServer(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var request struct {
		Directory string `json:"directory"`
		Mode      string `json:"mode"`
	}
	if r.Method == http.MethodPost {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			http.Error(w, "Refresh requires application/json", http.StatusUnsupportedMediaType)
			return
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			http.Error(w, "Invalid refresh request", http.StatusBadRequest)
			return
		}
		if err := decoder.Decode(new(interface{})); !errors.Is(err, io.EOF) {
			http.Error(w, "Invalid refresh request", http.StatusBadRequest)
			return
		}
		if request.Mode != "update" && request.Mode != "rescan" {
			http.Error(w, "Choose update or rescan", http.StatusBadRequest)
			return
		}
		if request.Directory == "." || request.Directory == "/" {
			request.Directory = ""
		}
		if request.Directory != "" && !validLibraryFile(request.Directory) {
			http.Error(w, "Choose a library-relative folder", http.StatusBadRequest)
			return
		}
	}
	// Serialize status, completion invalidation and launch. An idle response
	// must not reach a client before the completed scan's artwork is invalidated.
	libraryRefreshMu.Lock()
	defer libraryRefreshMu.Unlock()
	server := (&mpdAudioHandoff{host: host, port: port}).server()
	conflict := false
	state := libraryRefreshState{}
	err = withMPDAudio(host, port, func(conn *mpdAudioConnection) error {
		rows, err := conn.command("status")
		if err != nil {
			return err
		}
		state.JobID = refreshJob(rows)
		state.Running = state.JobID > 0
		if state.Running {
			libraryRefreshPending[server] = true
		} else if libraryRefreshPending[server] {
			folderCovers.invalidateServer(host, port)
			delete(libraryRefreshPending, server)
		}
		if r.Method == http.MethodGet {
			return nil
		}
		if state.Running {
			conflict = true
			return nil
		}
		command := request.Mode
		if request.Directory != "" {
			command += " " + mpdQuote(request.Directory)
		}
		rows, err = conn.command(command)
		if err != nil {
			return err
		}
		state.JobID = refreshJob(rows)
		if state.JobID == 0 {
			return errors.New("MPD did not return a refresh job ID")
		}
		state.Running = true
		libraryRefreshPending[server] = true
		return nil
	})
	if err != nil {
		http.Error(w, "MPD library refresh failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	if conflict {
		http.Error(w, "An MPD library refresh is already running", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPost {
		w.WriteHeader(http.StatusAccepted)
	}
	_ = json.NewEncoder(w).Encode(state)
}
