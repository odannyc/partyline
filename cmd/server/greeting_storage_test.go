package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/odannyc/partyline/partyline/models"
)

// TestDiskStorageRoundTrip covers the storage-volume adapter: a saved clip is
// written under the home's greeting directory with the content-type-derived
// extension, and Open reads back exactly what was written. Table-driven over the
// accepted audio types so the extension mapping is exercised too.
func TestDiskStorageRoundTrip(t *testing.T) {
	const home = models.HomeNumber(10001)

	tests := []struct {
		name        string
		contentType string
		wantExt     string
		body        string
	}{
		{name: "webm", contentType: "audio/webm", wantExt: ".webm", body: "webm-bytes"},
		{name: "ogg", contentType: "audio/ogg", wantExt: ".ogg", body: "ogg-bytes"},
		{name: "mp4", contentType: "audio/mp4", wantExt: ".mp4", body: "mp4-bytes"},
		{name: "mpeg", contentType: "audio/mpeg", wantExt: ".mp3", body: "mpeg-bytes"},
		{name: "wav", contentType: "audio/wav", wantExt: ".wav", body: "wav-bytes"},
		{name: "unknown falls back to .bin", contentType: "audio/flac", wantExt: ".bin", body: "x"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newDiskStorage(t.TempDir())
			ctx := context.Background()

			path, err := s.Save(ctx, home, tt.contentType, strings.NewReader(tt.body))
			if err != nil {
				t.Fatalf("Save: %v", err)
			}
			if filepath.Ext(path) != tt.wantExt {
				t.Fatalf("stored path %q ext = %q, want %q", path, filepath.Ext(path), tt.wantExt)
			}
			// The path is grouped under the home's greeting directory.
			if !strings.HasPrefix(path, filepath.Join("greetings", "10001")) {
				t.Fatalf("stored path %q not scoped to the home's greeting dir", path)
			}

			rc, err := s.Open(ctx, path)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer func() { _ = rc.Close() }()
			got, err := io.ReadAll(rc)
			if err != nil {
				t.Fatalf("read back: %v", err)
			}
			if string(got) != tt.body {
				t.Fatalf("read back %q, want %q", got, tt.body)
			}
		})
	}
}

// TestDiskStorageSaveIsUnique asserts a second save for the same home gets a
// distinct path, so a replacement greeting never overwrites the prior file
// (the prior file is left on the volume, eligible for later cleanup).
func TestDiskStorageSaveIsUnique(t *testing.T) {
	s := newDiskStorage(t.TempDir())
	ctx := context.Background()

	first, err := s.Save(ctx, 10001, "audio/webm", strings.NewReader("first"))
	if err != nil {
		t.Fatalf("first save: %v", err)
	}
	second, err := s.Save(ctx, 10001, "audio/webm", strings.NewReader("second"))
	if err != nil {
		t.Fatalf("second save: %v", err)
	}
	if first == second {
		t.Fatalf("two saves reused the path %q, want distinct files", first)
	}
}

// TestDiskStorageRemove asserts Remove deletes the stored file, a second
// Remove of the same path is not an error, and a path cannot escape the base.
func TestDiskStorageRemove(t *testing.T) {
	base := t.TempDir()
	s := newDiskStorage(base)
	ctx := context.Background()

	path, err := s.Save(ctx, 10001, "audio/webm", strings.NewReader("clip"))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := s.Remove(ctx, path); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, path)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("file still present after Remove (stat err = %v)", err)
	}
	if err := s.Remove(ctx, path); err != nil {
		t.Fatalf("second Remove = %v, want nil", err)
	}

	// A traversal path is confined to the base: the outside file survives.
	outside := filepath.Join(t.TempDir(), "keep.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	rel, err := filepath.Rel(base, outside)
	if err != nil {
		t.Fatalf("rel: %v", err)
	}
	if err := s.Remove(ctx, rel); err != nil {
		t.Fatalf("Remove traversal path = %v, want nil (nothing inside base)", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("Remove escaped the base dir: %v", err)
	}
}
