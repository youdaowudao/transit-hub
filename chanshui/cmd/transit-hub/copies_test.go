package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TransitHub's installed upgrade scripts build this directory; it must stay a
// byte-for-byte copy of the author's root package.
func TestEntryFilesMatchAuthorRoot(t *testing.T) {
	for _, name := range []string{"main.go", "main_rescore.go", "drain_signal_unix.go", "drain_signal_windows.go"} {
		copied, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		root, err := os.ReadFile(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(copied, root) {
			t.Errorf("cmd/transit-hub/%s differs from chanshui/%s; copy the author file again", name, name)
		}
	}
}
