package contextcatalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Config controls client-declared project registration.
type Config struct {
	Enabled    bool
	CatalogDir string
}

// configFile accepts the fields of the removed server-side AI layer, so an
// existing private file keeps working. Nothing in them is applied.
type configFile struct {
	SchemaVersion int    `json:"schema_version"`
	CatalogDir    string `json:"catalog_dir"`
	Registration  struct {
		Mode string `json:"mode"`
	} `json:"registration"`

	Maintenance json.RawMessage `json:"maintenance"`
	Write       json.RawMessage `json:"write"`
	Read        json.RawMessage `json:"read"`
	StateDir    json.RawMessage `json:"state_dir"`
	Profiles    json.RawMessage `json:"profiles"`
	Egress      json.RawMessage `json:"egress"`
	Limits      json.RawMessage `json:"limits"`
}

// LoadConfig reads the private registration file. An empty path disables
// registration.
func LoadConfig(path string) (Config, error) {
	if path == "" {
		return Config{}, nil
	}
	raw, err := readPrivate(path, 1<<20)
	if err != nil {
		return Config{}, errors.New("cannot read project registration configuration")
	}
	file := configFile{SchemaVersion: 1} // existing files may omit it
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&file) != nil || decoder.Decode(&extra) != io.EOF {
		return Config{}, errors.New("invalid project registration configuration")
	}
	if file.SchemaVersion != 1 {
		return Config{}, errors.New("unsupported project registration configuration schema")
	}
	for _, raw := range []json.RawMessage{file.Maintenance, file.Write, file.Read} {
		var feature struct {
			Enabled bool   `json:"enabled"`
			Mode    string `json:"mode"`
		}
		if len(raw) > 0 && json.Unmarshal(raw, &feature) == nil && (feature.Enabled || (feature.Mode != "" && feature.Mode != "off")) {
			slog.Warn("server-side AI was removed; its configuration is ignored")
			break
		}
	}
	switch file.Registration.Mode {
	case "", "off":
		return Config{}, nil
	case "client_declared":
	default:
		return Config{}, errors.New("invalid project registration mode")
	}
	if strings.TrimSpace(file.CatalogDir) == "" {
		return Config{}, errors.New("project registration requires catalog directory")
	}
	return Config{Enabled: true, CatalogDir: file.CatalogDir}, nil
}

// readPrivate refuses symlinks and files readable by other users.
func readPrivate(path string, max int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("private regular file required")
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW, 0)
	var f *os.File
	if err == nil {
		f = os.NewFile(uintptr(fd), path)
	}
	if err != nil {
		return nil, errors.New("cannot open private file")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("private file changed")
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(b)) > max {
		return nil, errors.New("private file exceeds limit")
	}
	return b, nil
}

// secureDir rejects symlinks on every directory component, including ancestors.
func secureDir(dir string) error {
	full, err := filepath.Abs(dir)
	if err != nil {
		return errors.New("invalid private state directory")
	}
	current := string(filepath.Separator)
	for _, part := range strings.Split(strings.TrimPrefix(full, string(filepath.Separator)), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			if mkdirErr := os.Mkdir(current, 0700); mkdirErr != nil && !os.IsExist(mkdirErr) {
				return errors.New("cannot create private state directory")
			}
			// Another process may have created this component. Validate it
			// before continuing; EEXIST does not establish a safe directory.
			info, err = os.Lstat(current)
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("unsafe private state directory")
		}
	}
	if err := os.Chmod(full, 0700); err != nil {
		return errors.New("cannot protect private state directory")
	}
	return nil
}
