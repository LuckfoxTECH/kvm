package langpack

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/rs/zerolog"
)

// Options is what the caller provides.
type Options struct {
	// Dir is the directory holding one file per pack. Optional, defaults to
	// DefaultDir.
	Dir string
	// Logger receives the packs that were skipped while listing. Optional, a
	// skipped pack is then silent.
	Logger *zerolog.Logger
}

// Store owns the pack directory. Build it with New.
type Store struct {
	dir  string
	logr *zerolog.Logger
}

// New prepares a store. The directory is not created until a pack is written,
// so a device that never uploads a pack does not grow an empty directory.
func New(opts *Options) *Store {
	if opts == nil {
		opts = &Options{}
	}
	dir := opts.Dir
	if dir == "" {
		dir = DefaultDir
	}
	return &Store{dir: dir, logr: opts.Logger}
}

// Dir reports the directory the store reads and writes.
func (s *Store) Dir() string { return s.dir }

// Path returns the file a pack with this code is stored in. It fails for a
// built-in locale and for a code that is not usable as a file name.
func (s *Store) Path(code string) (string, error) { return pathOf(s.dir, code) }

// Validate reports whether a pack could be stored. It is a method so a caller
// holding only the store does not need a second import.
func (s *Store) Validate(pack *Pack) error { return Validate(pack) }

// Read loads one pack from disk. The file name wins over the code stored inside
// the file, so a hand-edited pack can never claim another code.
func (s *Store) Read(code string) (*Pack, error) {
	path, err := pathOf(s.dir, code)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > MaxBytes {
		return nil, fmt.Errorf("language pack %q is larger than %d KB", code, MaxBytes/1024)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var pack Pack
	if err := json.Unmarshal(data, &pack); err != nil {
		return nil, fmt.Errorf("language pack %q is not valid JSON: %w", code, err)
	}
	pack.Code = code
	if err := Validate(&pack); err != nil {
		return nil, fmt.Errorf("language pack %q is invalid: %w", code, err)
	}
	return &pack, nil
}

// Write replaces the pack on disk atomically: the temporary file lives in the
// pack directory so the rename stays inside one filesystem, and a reader
// therefore sees either the old or the new pack, never a half written one.
func (s *Store) Write(pack *Pack) error {
	path, err := pathOf(s.dir, pack.Code)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(pack, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return fmt.Errorf("failed to create %s: %w", s.dir, err)
	}
	tmp, err := os.CreateTemp(s.dir, pack.Code+".json.tmp*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = os.Remove(tmpPath)
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

// Delete removes one pack. A missing pack reports os.ErrNotExist so the caller
// can tell it apart from a permission problem.
func (s *Store) Delete(code string) error {
	path, err := pathOf(s.dir, code)
	if err != nil {
		return err
	}
	return os.Remove(path)
}

// List returns every readable pack, sorted by code. A directory that does not
// exist yet is an empty list, not an error.
func (s *Store) List() ([]Info, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Info{}, nil
		}
		return nil, err
	}
	packs := make([]Info, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		code := strings.TrimSuffix(entry.Name(), ".json")
		if !codeRe.MatchString(code) || IsBuiltin(code) {
			continue
		}
		pack, err := s.Read(code)
		if err != nil {
			// One broken file must not hide the healthy ones: skip it and keep
			// going. The same file shows up as an error when selected directly.
			if s.logr != nil {
				s.logr.Warn().Err(err).Str("code", code).Msg("skipping unreadable language pack")
			}
			continue
		}
		packs = append(packs, Info{
			Code:    pack.Code,
			Name:    pack.Name,
			Entries: len(pack.Messages),
		})
	}
	sort.Slice(packs, func(i, j int) bool { return packs[i].Code < packs[j].Code })
	return packs, nil
}
