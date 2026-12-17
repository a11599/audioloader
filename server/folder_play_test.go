package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestFolderPlayReplacesQueue(t *testing.T) {
	previousDB := clientDB
	clientDB = t.TempDir()
	t.Cleanup(func() { clientDB = previousDB })
	for _, tc := range []struct {
		name, query, reject string
		wantFile            string
		wantQueue           []string
		wantStatus          int
		wantPlay            bool
	}{
		{"next retains skipped track", "/next?source=mpd", "", "", []string{"old/one.flac", "old/two.flac"}, http.StatusOK, false},
		{"previous retains skipped track", "/prev?source=mpd", "", "", []string{"old/one.flac", "old/two.flac"}, http.StatusOK, false},
		{"consume failure prevents skip", "/next?source=mpd", "consume", "", []string{"old/one.flac", "old/two.flac"}, http.StatusInternalServerError, false},
		{"stop preserves queue", "/stop?source=mpd", "", "", []string{"old/one.flac", "old/two.flac"}, http.StatusOK, false},
		{"stop failure is reported", "/stop?source=mpd", "stop", "", []string{"old/one.flac", "old/two.flac"}, http.StatusInternalServerError, false},
		{"play restarts stopped queue", "/play?source=mpd", "", "", []string{"old/one.flac", "old/two.flac"}, http.StatusOK, true},
		{"playpause starts stopped queue", "/playpause?source=mpd", "", "", []string{"old/one.flac", "old/two.flac"}, http.StatusOK, true},
		{"folder", "/addplay?directory=Artist", "", "", []string{"Artist/first.flac", "Artist/second.flac"}, http.StatusOK, true},
		{"folder plus appends without starting playback", "/queue_add?directory=Artist", "", "", []string{"old/one.flac", "old/two.flac", "Artist/first.flac", "Artist/second.flac"}, http.StatusOK, false},
		{"folder plus rejects invalid paths", "/queue_add?directory=../outside", "", "", []string{"old/one.flac", "old/two.flac"}, http.StatusBadRequest, false},
		{"folder plus propagates add failures", "/queue_add?directory=Artist", "add", "", []string{"old/one.flac", "old/two.flac"}, http.StatusInternalServerError, false},
		{"single file remains additive", "/addplay?file=Artist/first.flac", "", "", []string{"old/one.flac", "old/two.flac", "Artist/first.flac"}, http.StatusOK, true},
		{"clear rejected", "/addplay?directory=Artist", "clear", "", []string{"old/one.flac", "old/two.flac"}, http.StatusInternalServerError, false},
		{"folder add rejected", "/addplay?directory=Artist", "add", "", nil, http.StatusInternalServerError, false},
		{"radio replaces queue and records history", "/addplay?url=https://radio.example/live&stationuuid=fixture-station&name=Fixture&favicon=https://radio.example/logo.png&client_id=radio-user", "", "", []string{"https://radio.example/live"}, http.StatusOK, true},
		{"direct stream replaces queue", "/addplay?url=https://radio.example/live", "", "", []string{"https://radio.example/live"}, http.StatusOK, true},
		{"radio clear failure prevents playback", "/addplay?url=https://radio.example/live&stationuuid=fixture-station", "clear", "", []string{"old/one.flac", "old/two.flac"}, http.StatusInternalServerError, false},
		{"radio add failure prevents playback", "/addplay?url=https://radio.example/live&stationuuid=fixture-station", "add", "", nil, http.StatusInternalServerError, false},
		{"named radio add failure prevents playback", "/addplay?url=https://radio.example/live&name=Fixture", "addid", "", nil, http.StatusInternalServerError, false},
		{"radio tag failure prevents playback", "/addplay?url=https://radio.example/live&name=Fixture", "addtagid", "", []string{"https://radio.example/live"}, http.StatusInternalServerError, false},

		{"track click starts selected second track", "/play_file?file=Artist/second.flac", "", "Artist/second.flac", []string{"Artist/first.flac", "Artist/second.flac"}, http.StatusOK, true},
		{"track at library root", "/play_file?file=second.flac", "", "second.flac", []string{"first.flac", "second.flac"}, http.StatusOK, true},
		{"missing track preserves queue", "/play_file?file=missing.flac", "lsinfo", "", []string{"old/one.flac", "old/two.flac"}, http.StatusNotFound, false},
		{"invalid track preserves queue", "/play_file?file=../outside.flac", "", "", []string{"old/one.flac", "old/two.flac"}, http.StatusBadRequest, false},
		{"track clear rejected", "/play_file?file=Artist/second.flac", "clear", "", []string{"old/one.flac", "old/two.flac"}, http.StatusInternalServerError, false},
		{"track folder add rejected", "/play_file?file=Artist/second.flac", "add", "", nil, http.StatusInternalServerError, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			var mu sync.Mutex
			queue := []string{"old/one.flac", "old/two.flac"}
			played := false
			playedFile := ""
			consume := true // Simulate an existing MPD queue in the old mode.
			tags := map[string]string{}
			accepted := make(chan net.Conn, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				accepted <- conn
				defer conn.Close()
				_, _ = fmt.Fprint(conn, "OK MPD 0.24.0\n")
				scanner := bufio.NewScanner(conn)
				for scanner.Scan() {
					line := scanner.Text()
					command := strings.Fields(line)[0]
					if command == tc.reject {
						_, _ = fmt.Fprint(conn, "ACK [5@0] {} command rejected\n")
						continue
					}
					mu.Lock()
					switch command {
					case "consume":
						consume = line != "consume 0"
					case "next", "previous":
						if consume && len(queue) > 0 {
							queue = queue[1:]
						}
					case "status":
						_, _ = fmt.Fprint(conn, "state: stop\n")
					case "lsinfo":
						file := strings.Trim(strings.TrimPrefix(line, "lsinfo "), "\"")
						_, _ = fmt.Fprintf(conn, "file: %s\n", file)
					case "playlistinfo":
						for pos, file := range queue {
							_, _ = fmt.Fprintf(conn, "file: %s\nPos: %d\nId: %d\n", file, pos, 42+pos)
							if strings.HasPrefix(file, "https://radio.example/") {
								_, _ = fmt.Fprint(conn, "Title: On-air track\nName: Broadcast station\nArtist: Broadcast artist\nAlbum: Broadcast album\n")
							}
						}
					case "currentsong":
						if len(queue) > 0 {
							_, _ = fmt.Fprintf(conn, "file: %s\nTitle: On-air track\nName: Broadcast station\n", queue[0])
						}
					case "addid":
						file := strings.Trim(strings.TrimPrefix(line, "addid "), "\"")
						queue = append(queue, file)
						_, _ = fmt.Fprintf(conn, "Id: %d\n", 42+len(queue)-1)
					case "addtagid":
						var id int
						var tag, value string
						_, _ = fmt.Sscanf(line, "addtagid %d %q %q", &id, &tag, &value)
						if id == 42 {
							tags[tag] = value
						}
					case "playid":
						var id int
						_, _ = fmt.Sscanf(line, "playid %d", &id)
						if id >= 42 && id < 42+len(queue) {
							playedFile = queue[id-42]
							played = true
						}

					case "clear":
						queue = nil
					case "add":
						file := strings.Trim(strings.TrimPrefix(line, "add "), "\"")
						if file == "Artist" {
							queue = append(queue, "Artist/first.flac", "Artist/second.flac")
						} else if file == "." {
							queue = append(queue, "first.flac", "second.flac")
						} else {
							queue = append(queue, file)
						}
					case "play":
						played = true
					}
					mu.Unlock()
					_, _ = fmt.Fprint(conn, "OK\n")
				}
			}()
			response := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, tc.query+"&mpd_server="+url.QueryEscape(listener.Addr().String()), nil)
			mpdProxyHandler(response, req)
			conn := <-accepted
			t.Cleanup(func() { _ = conn.Close() })
			if response.Code != tc.wantStatus {
				t.Fatalf("HTTP %d: %s", response.Code, response.Body.String())
			}
			if strings.Contains(tc.query, "client_id=radio-user") {
				// Simulated broadcast tags now differ from the selected label.
				queued := httptest.NewRecorder()
				mpdProxyHandler(queued, httptest.NewRequest(http.MethodGet, "/queue?mpd_server="+url.QueryEscape(listener.Addr().String()), nil))
				var result struct {
					Queue []map[string]interface{} `json:"queue"`
				}
				if err := json.Unmarshal(queued.Body.Bytes(), &result); err != nil || len(result.Queue) != 1 || result.Queue[0]["title"] != "Fixture" || result.Queue[0]["artist"] != "" {
					t.Fatalf("queue lost the station display name: %s (%v)", queued.Body.String(), err)
				}
				now := httptest.NewRecorder()
				currentSongHandler(now, req)
				var state map[string]interface{}
				if err := json.Unmarshal(now.Body.Bytes(), &state); err != nil || state["display_title"] != "Fixture" || state["display_title_top"] != "https://radio.example/live" || state["radio_song"] != "On-air track" || state["albumart"] != "https://radio.example/logo.png" {
					t.Fatalf("radio now-playing lines are incorrect: %s (%v)", now.Body.String(), err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(queue, tc.wantQueue) || played != tc.wantPlay || playedFile != tc.wantFile {
				t.Fatalf("queue = %v, played = %t, file = %q; want %v, %t, %q", queue, played, playedFile, tc.wantQueue, tc.wantPlay, tc.wantFile)
			}
			if response.Code == http.StatusOK && (tc.wantPlay || strings.HasPrefix(tc.query, "/next?") || strings.HasPrefix(tc.query, "/prev?")) && consume {
				t.Fatal("playback or skip left consume mode enabled")
			}
			if strings.Contains(tc.query, "client_id=radio-user") {
				if tags["Name"] != "Fixture" || tags["Title"] != "Fixture" {
					t.Fatalf("station name was not added to MPD: %+v", tags)
				}
				history, err := readData("radio-user", "radio_history")
				if err != nil || !reflect.DeepEqual(history.RadioHistory, []string{"fixture-station"}) || history.Stations["fixture-station"].URL != "https://radio.example/live" {
					t.Fatalf("radio history was not recorded: %+v (%v)", history, err)
				}
			}
		})
	}
}
