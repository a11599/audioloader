package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/krisek/gompd/mpd"
)

func TestCoverCacheExpiryAndEmptyResults(t *testing.T) {
	c := newCoverCache(10)
	now := time.Unix(0, 0)
	c.now = func() time.Time { return now }
	for _, filename := range []string{"folder.jpg", ""} {
		key := coverCacheKey{host: "music", port: "6600", directory: filename}
		calls := 0
		load := func() (string, error) { calls++; return filename, nil }
		for i := 0; i < 2; i++ {
			got, err := c.lookup(context.Background(), key, load)
			if err != nil || got != filename {
				t.Fatalf("lookup=%q, %v", got, err)
			}
		}
		if calls != 1 {
			t.Fatalf("repeat lookup was not cached: %d calls", calls)
		}
		ttl := 15 * time.Minute
		if filename == "" {
			ttl = time.Minute
		}
		now = now.Add(ttl)
		_, _ = c.lookup(context.Background(), key, load)
		if calls != 2 {
			t.Fatal("expired cover result was not refreshed")
		}
	}
}

func TestCoverCacheBoundsAndMPDIsolation(t *testing.T) {
	c := newCoverCache(2)
	now := time.Unix(0, 0)
	c.now = func() time.Time { return now }
	keys := []coverCacheKey{
		{"first", "6600", "Album"}, {"second", "6600", "Album"}, {"second", "6601", "Album"},
	}
	for i, key := range keys {
		now = now.Add(time.Second)
		name := fmt.Sprintf("%d.jpg", i)
		got, err := c.lookup(context.Background(), key, func() (string, error) { return name, nil })
		if err != nil || got != name {
			t.Fatal("cover leaked across MPD server/port boundaries")
		}
	}
	if len(c.entries) != 2 {
		t.Fatal("cache exceeded its entry limit")
	}
	loaded := false
	_, _ = c.lookup(context.Background(), keys[0], func() (string, error) { loaded = true; return "new.jpg", nil })
	if !loaded {
		t.Fatal("oldest entry was not evicted")
	}
	c.invalidate(keys[0])
	if _, exists := c.entries[keys[0]]; exists {
		t.Fatal("missing file was not invalidated")
	}
}

func TestCoverCacheConcurrentRequestsAndFailures(t *testing.T) {
	c := newCoverCache(10)
	key := coverCacheKey{"music", "6600", "Album"}
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	load := func() (string, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return "folder.jpg", nil
	}
	var requests sync.WaitGroup
	for i := 0; i < 32; i++ {
		requests.Add(1)
		go func() {
			defer requests.Done()
			got, err := c.lookup(context.Background(), key, load)
			if err != nil || got != "folder.jpg" {
				t.Errorf("concurrent lookup=%q, %v", got, err)
			}
		}()
	}
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.lookup(ctx, key, load); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled waiter did not exit: %v", err)
	}
	close(release)
	requests.Wait()
	if calls.Load() != 1 {
		t.Fatalf("concurrent requests made %d MPD lookups", calls.Load())
	}
	c.invalidate(key)
	_, err := c.lookup(context.Background(), key, func() (string, error) { return "", errors.New("MPD unavailable") })
	if err == nil {
		t.Fatal("lookup failure was hidden")
	}
	got, err := c.lookup(context.Background(), key, func() (string, error) { return "recovered.jpg", nil })
	if err != nil || got != "recovered.jpg" {
		t.Fatal("transient MPD failure was cached")
	}
}

func TestSelectCover(t *testing.T) {
	for _, test := range []struct {
		files []mpd.Attrs
		want  string
	}{
		{[]mpd.Attrs{{"file": "song.flac"}}, ""},
		{[]mpd.Attrs{{"file": "photo.jpg"}, {"file": "folder.jpg"}}, "folder.jpg"},
		{[]mpd.Attrs{{"file": "BACK.png"}, {"file": "Front.png"}}, "Front.png"},
		{[]mpd.Attrs{{"file": "photo.gif"}, {"file": "other.jpg"}}, "photo.gif"},
	} {
		if got := selectCover(test.files); got != test.want {
			t.Errorf("selected %q, want %q", got, test.want)
		}
	}
}

func TestCoverHandlerCachesLookupsAndMissingArtwork(t *testing.T) {
	previousCache, previousLibrary := folderCovers, libraryPath
	folderCovers, libraryPath = newCoverCache(10), t.TempDir()
	t.Cleanup(func() { folderCovers, libraryPath = previousCache, previousLibrary })
	for _, directory := range []string{"Album", "Fail"} {
		if err := os.Mkdir(filepath.Join(libraryPath, directory), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(libraryPath, directory, "folder.jpg"), []byte("artwork"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted, done := make(chan net.Conn, 1), make(chan struct{})
	var mu sync.Mutex
	calls := map[string]int{}
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		accepted <- conn
		defer conn.Close()
		fmt.Fprint(conn, "OK MPD 0.24.0\n")
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "listfiles ") {
				directory := strings.Trim(strings.TrimPrefix(line, "listfiles "), "\"")
				mu.Lock()
				calls[directory]++
				fail := directory == "Fail" && calls[directory] == 1
				mu.Unlock()
				if fail {
					fmt.Fprint(conn, "ACK [5@0] {} temporary failure\n")
					continue
				}
				if directory != "Empty" {
					fmt.Fprint(conn, "file: folder.jpg\n")
				}
			}
			fmt.Fprint(conn, "OK\n")
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		select {
		case conn := <-accepted:
			conn.Close()
		default:
		}
		<-done
	})
	request := func(directory, responseType string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		query := url.Values{"directory": {directory}, "mpd_server": {listener.Addr().String()}, "response_type": {responseType}}
		coverHandler(response, httptest.NewRequest(http.MethodGet, "/cover?"+query.Encode(), nil))
		return response
	}
	for i := 0; i < 2; i++ {
		if response := request("Album", ""); response.Code != 200 || response.Body.String() != "artwork" {
			t.Fatalf("cover failed: %d %s", response.Code, response.Body.String())
		}
		if response := request("Empty", ""); response.Code != 200 || !bytes.Equal(response.Body.Bytes(), fallbackCover) {
			t.Fatal("missing cover did not use the embedded fallback")
		}
	}
	if response := request("Album", "redirect"); response.Code != 302 || response.Header().Get("Location") != "/music/Album/folder.jpg" {
		t.Fatal("cached cover redirect changed")
	}
	mu.Lock()
	if calls["Album"] != 1 || calls["Empty"] != 1 {
		t.Errorf("cover lookups were not cached: %v", calls)
	}
	mu.Unlock()
	if request("Fail", "").Code != 500 || request("Fail", "").Code != 200 {
		t.Fatal("MPD lookup failure was not retried")
	}
	if err := os.Remove(filepath.Join(libraryPath, "Album", "folder.jpg")); err != nil {
		t.Fatal(err)
	}
	if response := request("Album", ""); !bytes.Equal(response.Body.Bytes(), fallbackCover) {
		t.Fatal("deleted image did not fall back")
	}
	request("Album", "")
	mu.Lock()
	defer mu.Unlock()
	if calls["Album"] != 2 {
		t.Fatal("deleted cover did not invalidate its filename cache")
	}
}

func TestCoverCacheInvalidatesServerAndDiscardsOldLookups(t *testing.T) {
	c := newCoverCache(10)
	for key, value := range map[coverCacheKey]string{
		{"localhost", "6600", "Artist/Album"}:    "old.jpg",
		{"127.0.0.1", "6600", "Artist/Missing"}:  "",
		{"other-server", "6600", "Artist/Album"}: "other.jpg",
		{"localhost", "6601", "Artist/Album"}:    "other-port.jpg",
	} {
		value := value
		if _, err := c.lookup(context.Background(), key, func() (string, error) { return value, nil }); err != nil {
			t.Fatal(err)
		}
	}
	key := coverCacheKey{"::1", "6600", "Artist/Pending"}
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	t.Cleanup(func() { finish(); <-done })
	go func() {
		defer close(done)
		_, _ = c.lookup(context.Background(), key, func() (string, error) {
			close(started)
			<-release
			return "stale.jpg", nil
		})
	}()
	<-started
	c.invalidateServer("LOCALHOST", "6600")
	c.mu.Lock()
	if len(c.entries) != 2 || len(c.pending) != 0 {
		t.Error("server invalidation did not isolate cached hits, misses and pending lookups")
	}
	c.mu.Unlock()
	if got, err := c.lookup(context.Background(), key, func() (string, error) { return "fresh.jpg", nil }); err != nil || got != "fresh.jpg" {
		t.Fatalf("new request joined a stale lookup: %q, %v", got, err)
	}
	finish()
	<-done
	got, err := c.lookup(context.Background(), key, func() (string, error) { t.Error("fresh entry disappeared"); return "unexpected.jpg", nil })
	if err != nil || got != "fresh.jpg" {
		t.Fatalf("old lookup overwrote the refreshed cache: %q, %v", got, err)
	}
}
