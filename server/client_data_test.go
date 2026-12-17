package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUnsavedClientListsAreEmpty(t *testing.T) {
	previous := clientDB
	clientDB = t.TempDir()
	t.Cleanup(func() { clientDB = previous })
	for _, kind := range []string{"favourites", "history", "randomset", "radio_history"} {
		data, err := readData("guest", kind)
		if err != nil || len(data.Favourites)+len(data.History)+len(data.Randomset)+len(data.RadioHistory) != 0 {
			t.Errorf("unsaved %s should be empty, got %+v, %v", kind, data, err)
		}
	}
	files, err := os.ReadDir(clientDB)
	if err != nil || len(files) != 0 {
		t.Fatalf("reading empty lists created files: %v, %v", files, err)
	}
	if _, err := readData("../invalid", "history"); err == nil {
		t.Fatal("an invalid client ID was treated as a new client")
	}
}

func TestClientDataKeepsExistingContentAndReportsRealErrors(t *testing.T) {
	previous := clientDB
	clientDB = t.TempDir()
	t.Cleanup(func() { clientDB = previous })
	file := filepath.Join(clientDB, "guest.history.json")
	if err := os.WriteFile(file, []byte(`{"history":["Artist"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := readData("guest", "history")
	if err != nil || len(data.History) != 1 || data.History[0] != "Artist" {
		t.Fatalf("existing history changed: %+v, %v", data, err)
	}
	if err := os.WriteFile(file, []byte(`{"history":`), 0600); err != nil {
		t.Fatal(err)
	}
	var syntaxError *json.SyntaxError
	if _, err := readData("guest", "history"); !errors.As(err, &syntaxError) {
		t.Fatalf("corrupt JSON was not reported: %v", err)
	}
	if err := os.Mkdir(filepath.Join(clientDB, "guest.favourites.json"), 0700); err != nil {
		t.Fatal(err)
	}
	var pathError *os.PathError
	if _, err := readData("guest", "favourites"); !errors.As(err, &pathError) {
		t.Fatalf("an unreadable file was not reported: %v", err)
	}
}
