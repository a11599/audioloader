package main

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/krisek/gompd/mpd"
)

type coverCacheKey struct {
	host, port, directory string
}

type coverCacheEntry struct {
	filename string
	expires  time.Time
}

type coverLookup struct {
	done     chan struct{}
	filename string
	err      error
}

// Cache filenames, including empty results, rather than image data. Concurrent
// requests for the same MPD directory share one lookup; failures are not cached.
type coverCache struct {
	mu       sync.Mutex
	entries  map[coverCacheKey]coverCacheEntry
	pending  map[coverCacheKey]*coverLookup
	capacity int
	now      func() time.Time
}

func newCoverCache(capacity int) *coverCache {
	return &coverCache{
		entries:  make(map[coverCacheKey]coverCacheEntry),
		pending:  make(map[coverCacheKey]*coverLookup),
		capacity: capacity, now: time.Now,
	}
}

var folderCovers = newCoverCache(4096)

var coverImagePattern = regexp.MustCompile(`\.(jpg|jpeg|png|gif)$`)
var coverNamePattern = regexp.MustCompile(`(?i)folder|cover|front`)

func selectCover(files []mpd.Attrs) string {
	first := ""
	for _, entry := range files {
		name := entry["file"]
		if !coverImagePattern.MatchString(name) {
			continue
		}
		if coverNamePattern.MatchString(name) {
			return name
		}
		if first == "" {
			first = name
		}
	}
	return first
}

func (c *coverCache) lookup(ctx context.Context, key coverCacheKey, load func() (string, error)) (string, error) {
	c.mu.Lock()
	if entry, ok := c.entries[key]; ok {
		if c.now().Before(entry.expires) {
			c.mu.Unlock()
			return entry.filename, nil
		}
		delete(c.entries, key)
	}
	if lookup := c.pending[key]; lookup != nil {
		c.mu.Unlock()
		select {
		case <-lookup.done:
			return lookup.filename, lookup.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	lookup := &coverLookup{done: make(chan struct{})}
	c.pending[key] = lookup
	c.mu.Unlock()

	lookup.filename, lookup.err = load()
	c.mu.Lock()
	// An invalidation can detach this lookup while it is loading. Do not let
	// its stale result repopulate the cache or remove a newer pending lookup.
	current := c.pending[key] == lookup
	if current && lookup.err == nil {
		// Evict the entry closest to expiry when the cache is full. This also
		// removes expired entries without needing a background cleanup worker.
		if len(c.entries) >= c.capacity {
			var oldestKey coverCacheKey
			var oldest time.Time
			for key, entry := range c.entries {
				if oldest.IsZero() || entry.expires.Before(oldest) {
					oldestKey, oldest = key, entry.expires
				}
			}
			delete(c.entries, oldestKey)
		}
		ttl := 15 * time.Minute
		if lookup.filename == "" {
			ttl = time.Minute
		}
		c.entries[key] = coverCacheEntry{filename: lookup.filename, expires: c.now().Add(ttl)}
	}
	if current {
		delete(c.pending, key)
	}
	close(lookup.done)
	c.mu.Unlock()
	return lookup.filename, lookup.err
}

func (c *coverCache) invalidate(key coverCacheKey) {
	c.mu.Lock()
	delete(c.entries, key)
	delete(c.pending, key)
	c.mu.Unlock()
}

func (c *coverCache) invalidateServer(host, port string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	matches := func(key coverCacheKey) bool {
		return normalizeMPDPort(key.port) == normalizeMPDPort(port) &&
			(strings.EqualFold(key.host, host) || isLoopbackHost(key.host) && isLoopbackHost(host))
	}
	for key := range c.entries {
		if matches(key) {
			delete(c.entries, key)
		}
	}
	for key := range c.pending {
		if matches(key) {
			delete(c.pending, key)
		}
	}
}
