package main

import "testing"

func TestStoppedTrackRetainsDisplayMetadata(t *testing.T) {
	for _, track := range []map[string]interface{}{
		{"source": "mpd", "file": "Artist/Album/02 Song.flac", "Title": "Song", "Track": "02", "Artist": "Artist", "Album": "Album", "duration": 200.0},
		{"source": "mpd", "file": "Artist/Album/untagged.flac"},
		{"source": "mpd", "file": "https://radio.example/live", "Title": "On-air track", "Name": "Broadcast station", "radio_name": "Selected station"},
		{"source": "spotify", "file": "spotify:track:example", "Title": "Song", "Artist": "Artist", "Album": "Album", "albumart": "https://example.test/cover.jpg", "duration": 200.0},
	} {
		var playing map[string]interface{}
		for _, state := range []string{"play", "pause", "stop"} {
			input := make(map[string]interface{})
			for key, value := range track {
				input[key] = value
			}
			input["state"] = state
			result := processCurrentSong(input)
			if state == "play" {
				playing = result
				continue
			}
			for _, key := range []string{"file", "Title", "Artist", "Album", "Track", "albumart", "duration", "display_title", "display_title_top"} {
				if result[key] != playing[key] {
					t.Errorf("%s %s changed %s from %v to %v", track["source"], state, key, playing[key], result[key])
				}
			}
			if result["active"] != (state == "pause") {
				t.Errorf("%s has incorrect active state: %v", state, result["active"])
			}
		}
	}
	if empty := processCurrentSong(map[string]interface{}{"state": "stop"}); empty["display_title"] != "not playing" {
		t.Fatalf("empty queue lost its empty-state title: %v", empty)
	}
}
