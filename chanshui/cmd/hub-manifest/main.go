package main

import (
	"encoding/json"
	"os"
	"strings"
)

// Prints the build manifest TransitHub's maintenance scripts require.
func main() {
	version := ""
	if raw, err := os.ReadFile("UPSTREAM_VERSION"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "tag="); ok {
				version = v
			}
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"format": "author", "version": version})
}
