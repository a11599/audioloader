package main

import (
	"bufio"
	"context"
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
	"time"
)

type refreshMPD struct {
	mu       sync.Mutex
	job      int
	commands []string
	reject   string
	server   string
}

func newRefreshMPD(t *testing.T) *refreshMPD {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &refreshMPD{server: listener.Addr().String()}
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				fmt.Fprint(conn, "OK MPD 0.24.0\n")
				scanner := bufio.NewScanner(conn)
				for scanner.Scan() {
					command := scanner.Text()
					f.mu.Lock()
					f.commands = append(f.commands, command)
					if command == f.reject {
						fmt.Fprint(conn, "ACK [5@0] {} fixture rejection\n")
					} else {
						if command != "status" {
							f.job = 41
						}
						if f.job > 0 {
							fmt.Fprintf(conn, "updating_db: %d\n", f.job)
						}
						fmt.Fprint(conn, "OK\n")
					}
					f.mu.Unlock()
				}
			}()
		}
	}()
	t.Cleanup(func() { listener.Close(); workers.Wait() })
	return f
}

func (f *refreshMPD) request(method, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "/library_refresh?"+url.Values{"mpd_server": {f.server}}.Encode(), strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	libraryRefreshHandler(response, request)
	return response
}

func TestLibraryRefreshScopeModesAndStatus(t *testing.T) {
	for _, test := range []struct{ directory, mode, command string }{
		{".", "update", "update"}, {".", "rescan", "rescan"}, {"/", "rescan", "rescan"},
		{`Artist/Album "Deluxe"`, "update", `update "Artist/Album \"Deluxe\""`},
		{"Artist/Album", "rescan", `rescan "Artist/Album"`},
	} {
		t.Run(test.command, func(t *testing.T) {
			f := newRefreshMPD(t)
			body, _ := json.Marshal(map[string]string{"directory": test.directory, "mode": test.mode})
			response := f.request(http.MethodPost, string(body))
			if response.Code != http.StatusAccepted {
				t.Fatalf("start: %d %s", response.Code, response.Body.String())
			}
			var state libraryRefreshState
			json.Unmarshal(response.Body.Bytes(), &state)
			if !state.Running || state.JobID != 41 {
				t.Fatalf("wrong job state: %+v", state)
			}
			if response := f.request(http.MethodGet, ""); response.Body.String() != "{\"running\":true,\"job_id\":41}\n" {
				t.Fatalf("running status: %s", response.Body.String())
			}
			f.mu.Lock()
			f.job = 0
			f.mu.Unlock()
			if response := f.request(http.MethodGet, ""); response.Body.String() != "{\"running\":false,\"job_id\":0}\n" {
				t.Fatalf("finished status: %s", response.Body.String())
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if !reflect.DeepEqual(f.commands, []string{"status", test.command, "status", "status"}) {
				t.Fatalf("unexpected commands affecting playback: %v", f.commands)
			}
		})
	}
}

func TestLibraryRefreshRejectsInvalidRequests(t *testing.T) {
	for _, body := range []string{
		`{"directory":"../outside","mode":"update"}`, `{"directory":"/outside","mode":"rescan"}`,
		`{"directory":"https://example.test","mode":"update"}`, `{"directory":"Artist\nstop","mode":"update"}`,
		`{"directory":"Artist","mode":"unknown"}`, `{"directory":"Artist","mode":"update","extra":1}`,
		`{}{} `, `{`, `{}`,
	} {
		f := newRefreshMPD(t)
		response := f.request(http.MethodPost, body)
		if response.Code != http.StatusBadRequest || len(f.commands) != 0 {
			t.Fatalf("invalid request reached MPD: %s, status=%d commands=%v", body, response.Code, f.commands)
		}
	}
}

func TestLibraryRefreshConcurrentRequestsAndFailures(t *testing.T) {
	f := newRefreshMPD(t)
	var workers sync.WaitGroup
	responses := make(chan int, 2)
	for i := 0; i < 2; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			responses <- f.request(http.MethodPost, `{"directory":".","mode":"rescan"}`).Code
		}()
	}
	workers.Wait()
	first, second := <-responses, <-responses
	if first+second != http.StatusAccepted+http.StatusConflict || first == second {
		t.Fatalf("concurrent requests were not serialized: %d %d", first, second)
	}
	f.mu.Lock()
	f.reject, f.job = "status", 0
	f.mu.Unlock()
	if response := f.request(http.MethodGet, ""); response.Code != http.StatusBadGateway {
		t.Fatalf("MPD failure hidden: %d", response.Code)
	}
}

func TestLibraryRefreshClearsArtworkBeforeReportingCompletion(t *testing.T) {
	for _, mode := range []string{"fast", "observed", "external"} {
		t.Run(mode, func(t *testing.T) {
			f := newRefreshMPD(t)
			host, port, _ := net.SplitHostPort(f.server)
			key := coverCacheKey{host, port, "Artist/Album"}
			missing := coverCacheKey{host, port, "Artist/Missing"}
			other := coverCacheKey{"other-server", port, "Artist/Album"}
			for key, name := range map[coverCacheKey]string{key: "old.jpg", missing: "", other: "other.jpg"} {
				name := name
				if _, err := folderCovers.lookup(context.Background(), key, func() (string, error) { return name, nil }); err != nil {
					t.Fatal(err)
				}
			}
			f.request(http.MethodGet, "") // Idle without a refresh must not clear art.
			if mode == "external" {
				f.mu.Lock()
				f.job = 41
				f.mu.Unlock()
			} else if response := f.request(http.MethodPost, `{"directory":".","mode":"update"}`); response.Code != http.StatusAccepted {
				t.Fatal(response.Body.String())
			}
			if mode != "fast" {
				f.request(http.MethodGet, "")
			}
			folderCovers.mu.Lock()
			_, retained := folderCovers.entries[key]
			folderCovers.mu.Unlock()
			if !retained {
				t.Fatal("artwork invalidated before the scan finished")
			}
			f.mu.Lock()
			f.job = 0
			f.mu.Unlock()
			response := f.request(http.MethodGet, "")
			if response.Code != http.StatusOK || response.Body.String() != "{\"running\":false,\"job_id\":0}\n" {
				t.Fatalf("completion status: %d %s", response.Code, response.Body.String())
			}
			folderCovers.mu.Lock()
			_, stale := folderCovers.entries[key]
			_, staleMissing := folderCovers.entries[missing]
			_, unrelated := folderCovers.entries[other]
			folderCovers.mu.Unlock()
			if stale || staleMissing || !unrelated {
				t.Fatal("idle response arrived before scoped artwork invalidation")
			}
			_, _ = folderCovers.lookup(context.Background(), key, func() (string, error) { return "fresh.jpg", nil })
			f.request(http.MethodGet, "")
			folderCovers.mu.Lock()
			_, retained = folderCovers.entries[key]
			folderCovers.mu.Unlock()
			if !retained {
				t.Fatal("repeated idle polling cleared freshly loaded art")
			}
		})
	}
}
