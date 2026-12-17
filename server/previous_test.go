package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestPreviousTrackThreshold(t *testing.T) {
	for _, tc := range []struct {
		name, status, reject, action string
		code                         int
	}{
		{"over five seconds", "song: 1\nsongid: 73\nelapsed: 5.001\n", "", "seekid 73 0.000000", 200},
		{"exactly five seconds", "song: 1\nsongid: 73\nelapsed: 5.000\n", "", "previous", 200},
		{"under five seconds", "song: 1\nsongid: 73\nelapsed: 4.999\n", "", "previous", 200},
		{"first track over five", "song: 0\nsongid: 72\nelapsed: 6\n", "", "seekid 72 0.000000", 200},
		{"first track under five restarts even with repeat", "song: 0\nsongid: 72\nelapsed: 2\nrepeat: 1\n", "", "seekid 72 0.000000", 200},
		{"first track at zero restarts", "song: 0\nsongid: 72\nelapsed: 0\n", "", "seekid 72 0.000000", 200},
		{"first track at five restarts", "song: 0\nsongid: 72\nelapsed: 5\n", "", "seekid 72 0.000000", 200},
		{"empty queue", "state: stop\n", "", "", 200},
		{"legacy elapsed time", "song: 1\nsongid: 73\ntime: 9:200\n", "", "seekid 73 0.000000", 200},
		{"first queue entry restarts with shuffle", "song: 0\nsongid: 72\nelapsed: 2\nrandom: 1\n", "", "seekid 72 0.000000", 200},
		{"later shuffle entry uses MPD history", "song: 2\nsongid: 74\nelapsed: 2\nrandom: 1\n", "", "previous", 200},
		{"status failure", "", "status", "", 500},
		{"restart failure", "song: 1\nsongid: 73\nelapsed: 6\n", "seekid", "seekid 73 0.000000", 500},
		{"previous failure", "song: 1\nsongid: 73\nelapsed: 2\n", "previous", "previous", 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			accepted := make(chan net.Conn, 1)
			var mu sync.Mutex
			var commands []string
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
					mu.Lock()
					commands = append(commands, line)
					mu.Unlock()
					if strings.Fields(line)[0] == tc.reject {
						_, _ = fmt.Fprint(conn, "ACK [5@0] {} command rejected\n")
						continue
					}
					if line == "status" {
						_, _ = fmt.Fprint(conn, tc.status)
					}
					_, _ = fmt.Fprint(conn, "OK\n")
				}
			}()
			response := httptest.NewRecorder()
			mpdProxyHandler(response, httptest.NewRequest(http.MethodGet, "/prev?source=mpd&mpd_server="+listener.Addr().String(), nil))
			conn := <-accepted
			t.Cleanup(func() { _ = conn.Close() })
			if response.Code != tc.code {
				t.Fatalf("HTTP %d: %s", response.Code, response.Body.String())
			}
			want := []string{"consume 0", "status"}
			if tc.action != "" {
				want = append(want, tc.action)
			}
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(commands, want) {
				t.Fatalf("commands = %v, want %v", commands, want)
			}
		})
	}
}
