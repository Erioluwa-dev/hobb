package disk

import (
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/pathkey"
)

const cacheVersion = 1

type ident struct {
	ID    FileID
	Links uint32
}

// dirIdents holds the identities of one directory's files. Mtime is the
// directory's own modification time, which changes whenever an entry is
// added, removed or renamed, so a match means the names still point at the
// same files.
type dirIdents struct {
	Mtime int64
	Files map[string]ident
}

// identCache is the cache of one worktree, keyed by directory path relative
// to the worktree root. It never holds sizes: those always come from the
// fresh listing.
type identCache struct {
	Version int
	Root    string
	Dirs    map[string]dirIdents
}

// CacheDir is $HOBB_HOME\du-cache, else %LOCALAPPDATA%\hobb\du-cache.
func CacheDir() (string, error) {
	return home.File("du-cache")
}

func cacheFile(dir, root string) string {
	sum := sha256.Sum256([]byte(pathkey.Of(filepath.Clean(root))))
	return filepath.Join(dir, hex.EncodeToString(sum[:12])+".gob")
}

// loadCache returns an empty cache when the file is missing. A file that
// cannot be decoded or belongs to another root also yields an empty cache,
// plus an error the caller reports as a warning; the scan then rewrites it.
func loadCache(path, root string) (identCache, error) {
	empty := identCache{Version: cacheVersion, Root: root, Dirs: map[string]dirIdents{}}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return empty, fmt.Errorf("open du cache: %w", err)
	}
	defer f.Close()
	var c identCache
	if err := gob.NewDecoder(f).Decode(&c); err != nil {
		return empty, fmt.Errorf("ignoring corrupt du cache %s: %w", path, err)
	}
	if c.Version != cacheVersion || !pathkey.Equal(c.Root, root) || c.Dirs == nil {
		return empty, fmt.Errorf("ignoring du cache %s: written for another version or root", path)
	}
	return c, nil
}

// saveCache writes through a temp file so a crash or a concurrent run never
// leaves a half-written cache behind.
func saveCache(path string, c identCache) error {
	if err := home.Folder(path); err != nil {
		return fmt.Errorf("create du cache dir: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "du-*.tmp")
	if err != nil {
		return fmt.Errorf("create du cache: %w", err)
	}
	encErr := gob.NewEncoder(tmp).Encode(c)
	closeErr := tmp.Close()
	if err := errors.Join(encErr, closeErr); err != nil {
		return errors.Join(fmt.Errorf("write du cache: %w", err), os.Remove(tmp.Name()))
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return errors.Join(fmt.Errorf("replace du cache: %w", err), os.Remove(tmp.Name()))
	}
	return nil
}
