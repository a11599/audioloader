package main

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/krisek/gompd/mpd"
	"github.com/rs/zerolog/log"
)

var radioNamesMu sync.Mutex

// MPD's stream tags can be replaced by ICY updates. Keep the chosen labels in
// app data as well, scoped to the MPD server and exact stream URL.
type radioStation struct {
	Name    string `json:"name"`
	Favicon string `json:"favicon,omitempty"`
}

// Earlier versions saved just the name. Preserve those labels when loading.
func (station *radioStation) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		return json.Unmarshal(data, &station.Name)
	}
	type plain radioStation
	return json.Unmarshal(data, (*plain)(station))
}

type radioNameRegistry map[string]map[string]radioStation

func readRadioNames() (radioNameRegistry, error) {
	data, err := os.ReadFile(filepath.Join(clientDB, "radio-names.json"))
	if errors.Is(err, os.ErrNotExist) {
		return radioNameRegistry{}, nil
	}
	if err != nil {
		return nil, err
	}
	names := radioNameRegistry{}
	err = json.Unmarshal(data, &names)
	if names == nil {
		names = radioNameRegistry{}
	}
	return names, err
}

func radioServerKey(r *http.Request) string {
	host, port, _ := requestMPDServer(r)
	return net.JoinHostPort(strings.ToLower(host), normalizeMPDPort(port))
}

func rememberRadioName(r *http.Request, stream, name, favicon string) error {
	radioNamesMu.Lock()
	defer radioNamesMu.Unlock()
	names, err := readRadioNames()
	if err != nil {
		return err
	}
	key := radioServerKey(r)
	if names[key] == nil {
		names[key] = map[string]radioStation{}
	}
	names[key][stream] = radioStation{Name: name, Favicon: favicon}
	data, err := json.Marshal(names)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(clientDB, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(clientDB, ".radio-names.*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(clientDB, "radio-names.json"))
}

func radioNamesForRequest(r *http.Request) map[string]radioStation {
	radioNamesMu.Lock()
	defer radioNamesMu.Unlock()
	names, err := readRadioNames()
	if err != nil {
		log.Warn().Err(err).Msg("Could not read saved radio names")
	}
	return names[radioServerKey(r)]
}

func radioDisplayName(names map[string]radioStation, song mpd.Attrs) string {
	stream, err := url.Parse(song["file"])
	if err != nil || (stream.Scheme != "http" && stream.Scheme != "https") {
		return ""
	}
	if name := names[song["file"]].Name; name != "" {
		return name
	}
	return song["Name"]
}

func applyRadioMetadata(r *http.Request, song mpd.Attrs, state map[string]interface{}) {
	stations := radioNamesForRequest(r)
	name := radioDisplayName(stations, song)
	if name == "" {
		return
	}
	state["radio_name"] = name
	// Title may initially contain the label we added to MPD. Show only a
	// distinct broadcast title alongside the station's name.
	title := strings.TrimSpace(song["Title"])
	if title != "" && !strings.EqualFold(title, name) && !strings.EqualFold(title, strings.TrimSpace(song["Name"])) && title != song["file"] {
		state["radio_song"] = title
	}
	if art := stations[song["file"]].Favicon; strings.HasPrefix(art, "https://") || strings.HasPrefix(art, "http://") {
		state["albumart"] = art
	}
}
