package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBeadsGuardDetectsSameSizeConfigurationWrites(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"metadata.json", "config.yaml"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := snapshotFiles(dir, []string{name})
			if err := os.WriteFile(path, []byte("replaced"), 0o600); err != nil {
				t.Fatal(err)
			}
			diff := diffSnapshots(before, snapshotFiles(dir, []string{name}))
			if !strings.Contains(diff, name+": content changed") {
				t.Fatalf("same-size overwrite not detected: %q", diff)
			}
			if strings.Contains(diff, "original") || strings.Contains(diff, "replaced") {
				t.Fatal("guard leaked configuration content")
			}
		})
	}
}
