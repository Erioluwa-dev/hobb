package home

import (
	"errors"
	"os"
	"path/filepath"
)

// Folder makes the folder of the state file at path, for this user only. The
// state home is tightened when it exists with wider rights; a folder someone
// chose for a single file, or shares as /tmp is shared, keeps its own.
func Folder(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	base, err := Dir()
	if err != nil {
		return nil // no state home, so the path was chosen
	}
	if rel, err := filepath.Rel(base, dir); err != nil || !filepath.IsLocal(rel) {
		return nil
	}
	st, err := os.Stat(dir)
	if err != nil || st.Mode()&os.ModeSticky != 0 || st.Mode().Perm()&0o077 == 0 {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// Append writes line and a newline to the state file at path in one O_APPEND
// write, so writers at the same moment never interleave inside a line.
func Append(path string, line []byte) error {
	if err := Folder(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// Files of earlier versions could be read by others. A chosen device or
	// pipe has no rights of ours to change.
	if st, err := f.Stat(); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o077 != 0 {
		if err := f.Chmod(0o600); err != nil {
			return errors.Join(err, f.Close())
		}
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		// The write error is the one worth reporting.
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Write replaces the state file at path in one step, so a crash or a second
// writer never leaves half of it.
func Write(path string, b []byte) error { return write(path, b, false) }

// WriteSync is Write that waits for the disk, for a file whose loss would
// matter. Writers under a short lock use Write: a busy disk can take seconds.
func WriteSync(path string, b []byte) error { return write(path, b, true) }

func write(path string, b []byte, sync bool) error {
	if err := Folder(path); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+"-*.tmp") // 0600
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil && sync {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
