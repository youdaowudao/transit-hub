//go:build unix

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteManifestPreservesArtifactAndSafePermissions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		initial os.FileMode
		want    os.FileMode
	}{
		{"other writable", 0o777, 0o775},
		{"already safe", 0o750, 0o750},
		{"no staged build", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			const content = "fixture executable"
			if err := os.WriteFile("UPSTREAM_VERSION", []byte("tag=v0.1.142\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.initial != 0 {
				if err := os.MkdirAll(filepath.Dir(stagedBinary), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(stagedBinary, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(stagedBinary, tc.initial); err != nil {
					t.Fatal(err)
				}
			}
			var output bytes.Buffer
			if err := writeManifest(&output); err != nil {
				t.Fatal(err)
			}
			if got := output.String(); got != "{\"format\":\"author\",\"version\":\"v0.1.142\"}\n" {
				t.Fatalf("unexpected manifest: %q", got)
			}
			if tc.initial == 0 {
				if _, err := os.Stat(stagedBinary); !os.IsNotExist(err) {
					t.Fatalf("unexpected staged binary: %v", err)
				}
				return
			}
			info, err := os.Stat(stagedBinary)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != tc.want {
				t.Errorf("staged binary mode = %04o, want %04o", got, tc.want)
			}
			got, err := os.ReadFile(stagedBinary)
			if err != nil || string(got) != content {
				t.Fatalf("staged binary content changed: %q, %v", got, err)
			}
		})
	}
}

func TestWriteManifestRejectsLinkedArtifact(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(stagedBinary), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "other-file")
	if err := os.WriteFile(target, []byte("other file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, stagedBinary); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := writeManifest(&output); err == nil || output.Len() != 0 {
		t.Fatalf("linked artifact produced a manifest: %q, %v", &output, err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o666 {
		t.Errorf("linked target mode = %04o, want 0666", got)
	}
}
