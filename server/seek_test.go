package main

import (
	"bufio"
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

func TestSeekMPDTrack(t *testing.T) {
	for _, tc := range []struct {
		name, position, state, duration, expected, reject string
		code                                              int
		seek                                              string
	}{
		{"fractional", "30.5", "play", "100", "77", "", 200, "seekid 77 30.500000"},
		{"paused", "20", "pause", "100", "77", "", 200, "seekid 77 20.000000"},
		{"clamp to duration", "150", "play", "100", "77", "", 200, "seekid 77 100.000000"},
		{"negative", "-1", "play", "100", "77", "", 400, ""},
		{"NaN", "NaN", "play", "100", "77", "", 400, ""},
		{"infinite", "Inf", "play", "100", "77", "", 400, ""},
		{"empty", "", "play", "100", "77", "", 400, ""},
		{"changed track", "20", "play", "100", "78", "", 409, ""},
		{"stopped", "20", "stop", "100", "77", "", 409, ""},
		{"stream", "20", "play", "0", "77", "", 409, ""},
		{"seek rejected", "20", "play", "100", "77", "seekid", 500, "seekid 77 20.000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			accepted := make(chan net.Conn, 1)
			var mu sync.Mutex
			var mutations []string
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
					switch line {
					case "status":
						_, _ = fmt.Fprintf(conn, "state: %s\nsongid: 77\nduration: %s\n", tc.state, tc.duration)
					case "currentsong":
						_, _ = fmt.Fprint(conn, "file: Artist/song.flac\n")
					default:
						mu.Lock()
						mutations = append(mutations, line)
						mu.Unlock()
					}
					if strings.Fields(line)[0] == tc.reject {
						_, _ = fmt.Fprint(conn, "ACK [5@0] {} command rejected\n")
					} else {
						_, _ = fmt.Fprint(conn, "OK\n")
					}
				}
			}()
			query := url.Values{"source": {"mpd"}, "mpd_server": {listener.Addr().String()}, "position": {tc.position}, "track_id": {tc.expected}, "file": {"Artist/song.flac"}}
			response := httptest.NewRecorder()
			mpdProxyHandler(response, httptest.NewRequest(http.MethodGet, "/seek?"+query.Encode(), nil))
			conn := <-accepted
			t.Cleanup(func() { _ = conn.Close() })
			if response.Code != tc.code {
				t.Fatalf("HTTP %d: %s", response.Code, response.Body.String())
			}
			var want []string
			if tc.seek != "" {
				want = []string{tc.seek}
			}
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(mutations, want) {
				t.Fatalf("seek changed playback or queue unexpectedly: %v, want %v", mutations, want)
			}
		})
	}
}
