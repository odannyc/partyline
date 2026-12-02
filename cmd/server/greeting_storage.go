package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// diskStorage is the real greeting/message storage volume: it writes audio
// clips to files under a base directory (a local Docker volume in deployment,
// configured via PARTYLINE_STORAGE_DIR). It satisfies services.GreetingStorage
// and is constructed here at the composition root and injected inward, so the
// MachineService depends only on the interface, never on the filesystem.
//
// Files are laid out per home (<base>/greetings/<home>/<random>.<ext>) so a
// home's media is grouped and a new greeting never collides with an old one;
// the service replaces the previous greeting's METADATA, and the stale file is
// left on the volume eligible for later cleanup (per the design note on
// GREETING: "old file eligible for cleanup").
type diskStorage struct {
	base string
}

// newDiskStorage returns a storage adapter rooted at base. The directory is
// created lazily on first Save, so construction never fails and an empty volume
// is fine on a fresh checkout.
func newDiskStorage(base string) *diskStorage {
	return &diskStorage{base: base}
}

var _ services.GreetingStorage = (*diskStorage)(nil)

// greetingExtensions maps the normalized audio content types the service
// accepts to a file extension, so stored files are recognizable on the volume.
// An unknown type (the service validates first, so this is defensive) falls
// back to ".bin".
var greetingExtensions = map[string]string{
	"audio/webm":  ".webm",
	"audio/ogg":   ".ogg",
	"audio/mp4":   ".mp4",
	"audio/mpeg":  ".mp3",
	"audio/wav":   ".wav",
	"audio/wave":  ".wav",
	"audio/x-wav": ".wav",
}

func extensionFor(contentType string) string {
	if ext, ok := greetingExtensions[contentType]; ok {
		return ext
	}
	return ".bin"
}

// Save writes the clip to a fresh file under the home's greeting directory and
// returns the path (relative to the base) recorded in the greeting metadata.
// The clip is streamed to disk rather than buffered again. contentType has
// already been validated by the service and only picks the file extension.
func (s *diskStorage) Save(_ context.Context, home models.HomeNumber, contentType string, audio io.Reader) (string, error) {
	dir := filepath.Join("greetings", fmt.Sprintf("%d", int(home)))
	absDir := filepath.Join(s.base, dir)
	if err := os.MkdirAll(absDir, 0o755); err != nil {
		return "", fmt.Errorf("cmd/server: create greeting dir: %w", err)
	}

	name, err := randomName()
	if err != nil {
		return "", err
	}
	rel := filepath.Join(dir, name+extensionFor(contentType))
	abs := filepath.Join(s.base, rel)

	f, err := os.Create(abs)
	if err != nil {
		return "", fmt.Errorf("cmd/server: create greeting file: %w", err)
	}
	if _, err := io.Copy(f, audio); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("cmd/server: write greeting file: %w", err)
	}
	// Close explicitly (not deferred) so a close error on the final flush is
	// reported rather than swallowed; the metadata is only recorded after the
	// bytes are safely on the volume.
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("cmd/server: close greeting file: %w", err)
	}
	return rel, nil
}

// Open reads back a stored clip by the path Save returned. The path is always a
// relative key under the base directory; it is joined to the base and cleaned
// so it can never escape the volume.
func (s *diskStorage) Open(_ context.Context, path string) (io.ReadCloser, error) {
	abs := filepath.Join(s.base, filepath.Clean("/"+path))
	f, err := os.Open(abs)
	if err != nil {
		return nil, fmt.Errorf("cmd/server: open greeting file: %w", err)
	}
	return f, nil
}

// Remove deletes a stored clip by the path Save returned, confined to the base
// directory the same way Open is. A file that is already gone is not an error,
// so a repeated delete is safe.
func (s *diskStorage) Remove(_ context.Context, path string) error {
	abs := filepath.Join(s.base, filepath.Clean("/"+path))
	if err := os.Remove(abs); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cmd/server: remove greeting file: %w", err)
	}
	return nil
}

// randomName returns a short random hex string used as a unique file stem so a
// new greeting never overwrites a prior file.
func randomName() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("cmd/server: random file name: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
