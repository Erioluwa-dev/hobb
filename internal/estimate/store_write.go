package estimate

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/Erioluwa-dev/hobb/internal/home"
)

// saveHistory replaces path with b in one step. The caller holds the writer
// lock. The temporary file is created once, so a retried replace still commits
// the same bytes.
func saveHistory(path string, b []byte) error {
	if err := home.Folder(path); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	err = errors.Join(err, f.Close())
	if err == nil {
		err = replaceHistoryFile(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
