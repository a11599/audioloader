package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/krisek/gompd/mpd"
)

func TestRadioDisplayNamesPersistAndStayScopedToTheirMPDServer(t *testing.T) {
	previousDB := clientDB
	clientDB = t.TempDir()
	t.Cleanup(func() { clientDB = previousDB })
	request := httptest.NewRequest("GET", "/addplay?mpd_server=music.local:6600", nil)
	stream := "https://radio.example/live?quality=high&format=mp3"
	label := `Rádió "Live" & more`
	if err := rememberRadioName(request, stream, label, "https://radio.example/logo.png"); err != nil {
		t.Fatal(err)
	}
	// Each read reloads persisted data, including after an app restart.
	song := mpd.Attrs{"file": stream, "Title": "Current song", "Name": "Broadcast name"}
	if got := radioDisplayName(radioNamesForRequest(request), song); got != label {
		t.Fatalf("display name = %q, want %q", got, label)
	}
	other := httptest.NewRequest("GET", "/queue?mpd_server=other.local:6600", nil)
	if got := radioDisplayName(radioNamesForRequest(other), song); got != "Broadcast name" {
		t.Fatalf("station name leaked across MPD servers: %q", got)
	}
	info, err := os.Stat(filepath.Join(clientDB, "radio-names.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("radio metadata should be private: %v", err)
	}
	for _, song := range []mpd.Attrs{
		{"file": "Artist/Album/track.flac", "Name": "Local metadata"},
		{"file": "spotify:track:example", "Name": "Spotify metadata"},
		{"file": "https://example.test/track.mp3", "Title": "Remote track"},
	} {
		if got := radioDisplayName(radioNamesForRequest(request), song); got != "" {
			t.Fatalf("non-radio entry acquired a station label: %v", song)
		}
	}
}

func TestRadioSongMetadataAndStationArtwork(t *testing.T) {
	previousDB := clientDB
	clientDB = t.TempDir()
	t.Cleanup(func() { clientDB = previousDB })
	request := httptest.NewRequest("GET", "/currentsong?mpd_server=music.local:6600", nil)
	stream := "https://radio.example/live"
	if err := rememberRadioName(request, stream, "Selected station", "https://radio.example/logo.png"); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"Artist - Song", "Next song", "", "Selected station", "Broadcast name", stream} {
		song := mpd.Attrs{"file": stream, "Name": "Broadcast name", "Title": title}
		state := map[string]interface{}{"file": stream, "Title": title, "state": "play"}
		applyRadioMetadata(request, song, state)
		state = processCurrentSong(state)
		if state["display_title"] != "Selected station" || state["display_title_top"] != stream || state["albumart"] != "https://radio.example/logo.png" {
			t.Fatalf("station identity changed with broadcast title %q: %+v", title, state)
		}
		wantSong := ""
		if title == "Artist - Song" || title == "Next song" {
			wantSong = title
		}
		gotSong, _ := state["radio_song"].(string)
		if gotSong != wantSong {
			t.Fatalf("broadcast title %q: radio_song=%q want %q", title, gotSong, wantSong)
		}
	}
	if err := rememberRadioName(request, stream, "Selected station", "data:image/svg+xml,invalid"); err != nil {
		t.Fatal(err)
	}
	state := map[string]interface{}{}
	applyRadioMetadata(request, mpd.Attrs{"file": stream}, state)
	if state["albumart"] != nil {
		t.Fatal("artwork URL rejected by radio cards was accepted for now playing")
	}
}

func TestLegacyRadioNameRecordsRemainReadable(t *testing.T) {
	previousDB := clientDB
	clientDB = t.TempDir()
	t.Cleanup(func() { clientDB = previousDB })
	stream := "https://radio.example/live"
	data, err := json.Marshal(map[string]map[string]string{"music.local:6600": {stream: "Existing station"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clientDB, "radio-names.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", "/currentsong?mpd_server=music.local:6600", nil)
	state := map[string]interface{}{}
	applyRadioMetadata(request, mpd.Attrs{"file": stream, "Title": "Artist - Song"}, state)
	if state["radio_name"] != "Existing station" || state["radio_song"] != "Artist - Song" {
		t.Fatalf("legacy record was not preserved: %+v", state)
	}
}
