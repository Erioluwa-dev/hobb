package autoarchive

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
)

var idRef = regexp.MustCompile(`^[0-9a-f][0-9a-f-]{7,35}$`)

func keepPath() (string, error) { return home.File("archive-keep.json") }

// Kept is the owner's list of folders and session ids never archived unasked.
// A list that cannot be read is an error, never an empty list.
func Kept() ([]string, error) {
	path, err := keepPath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []string
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w; fix or delete the file", path, err)
	}
	return out, nil
}

// patience bounds the wait for another writer of the list.
const patience = 5 * time.Second

// change holds a lock over reading, changing and replacing the list, so two at
// once lose nothing. It says whether fn changed its length.
func change(fn func([]string) []string) (bool, error) {
	path, err := keepPath()
	if err != nil {
		return false, err
	}
	if err := home.Folder(path); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	defer f.Close() // also unlocks
	end := time.Now().Add(patience)
	if err := retry(end, func() error { return tryLock(f) }); err != nil {
		return false, fmt.Errorf("cannot lock the keep list: %w; try again", err)
	}
	list, err := Kept()
	if err != nil {
		return false, err
	}
	n := len(list)
	list = fn(list)
	if len(list) == n {
		return false, nil
	}
	b, err := json.Marshal(list)
	if err != nil {
		return false, err
	}
	// Windows refuses to replace a file while a reader has it open.
	return true, retry(end, func() error { return home.Write(path, b) })
}

// retry runs fn until it succeeds or end has passed.
func retry(end time.Time, fn func() error) error {
	for {
		err := fn()
		if err == nil || time.Now().After(end) {
			return err
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// entry turns what was typed into what is stored: a folder's real path, or a
// session id (or its first 8 characters or more).
func entry(ref string) (string, error) {
	if st, err := os.Stat(ref); err == nil && st.IsDir() {
		abs, err := filepath.Abs(ref)
		if err != nil {
			return "", err
		}
		return resolve(abs), nil
	}
	if idRef.MatchString(ref) {
		return ref, nil
	}
	return "", fmt.Errorf("%q is neither a folder nor a session id (8 characters or more)", ref)
}

// Keep adds ref and returns what was stored.
func Keep(ref string) (string, error) {
	e, err := entry(ref)
	if err != nil {
		return "", err
	}
	_, err = change(func(list []string) []string {
		if slices.Contains(list, e) {
			return list
		}
		return append(list, e)
	})
	return e, err
}

// Unkeep removes ref, as typed or as it would be stored. A folder that no
// longer exists is removed by its listed path.
func Unkeep(ref string) (bool, error) {
	e, err := entry(ref)
	if err != nil {
		e = ref
	}
	return change(func(list []string) []string {
		return slices.DeleteFunc(list, func(x string) bool { return x == e || x == ref })
	})
}
