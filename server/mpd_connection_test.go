package main

import (
	"bufio"
	"fmt"
	"net"
	"testing"

	"github.com/krisek/gompd/mpd"
)

func TestMPDReconnectsBeforeUsingIdleClosedConnection(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	firstClosed := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 2; i++ {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = fmt.Fprint(conn, "OK MPD 0.24.0\n")
			scanner := bufio.NewScanner(conn)
			for scanner.Scan() {
				if scanner.Text() == "status" {
					_, _ = fmt.Fprint(conn, "state: play\nOK\n")
					break
				}
				_, _ = fmt.Fprint(conn, "OK\n") // ping before reusing a connection
			}
			_ = conn.Close()
			if i == 0 {
				close(firstClosed) // MPD's idle timeout, after a successful response
			}
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done })
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	manager := newMPDConnectionManager()
	read := func() error {
		return manager.withClient(host, port, "default", func(client *mpd.Client) error {
			state, err := client.Status()
			if err == nil && state["state"] != "play" {
				t.Errorf("unexpected state: %v", state)
			}
			return err
		})
	}
	if err := read(); err != nil {
		t.Fatal(err)
	}
	<-firstClosed
	if err := read(); err != nil {
		t.Fatalf("first request after an idle disconnect failed instead of reconnecting: %v", err)
	}
}
