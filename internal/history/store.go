package history

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
)

const (
	keepMinutes = 48 * time.Hour
	keepDays    = 90 * 24 * time.Hour
	maxBytes    = 32 << 20
)

// ErrTaken: another watch already records.
var ErrTaken = errors.New("another hobb watch already records history")

// Store is the one writer of the history folder.
type Store struct {
	dir     string
	lock    *os.File
	Key     []byte
	Ended   time.Time // of the last minute on file, zero for none
	maxSize int64
	torn    bool // the last append failed, perhaps in the middle of its line
}

// Dir is where history lives.
func Dir() (string, error) { return home.File("history") }

// Open takes the folder for writing until Close or the end of the process.
func Open(dir string) (*Store, error) {
	s := &Store{dir: dir, maxSize: maxBytes}
	if err := home.Folder(s.minutes()); err != nil {
		return nil, err
	}
	var err error
	if s.lock, err = lock(filepath.Join(dir, "lock")); err != nil {
		return nil, err
	}
	// A crash in the middle of a replace leaves its copy, which no limit counts.
	left, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	for _, f := range left {
		_ = os.Remove(f) // tried again at the next start
	}
	// A short key is one a power cut emptied; it would hide next to nothing.
	if s.Key, err = ReadKey(dir); errors.Is(err, fs.ErrNotExist) || err == nil && len(s.Key) < 32 {
		s.Key = make([]byte, 32)
		_, _ = rand.Read(s.Key) // never fails
		err = home.Write(filepath.Join(dir, "key"), s.Key)
	}
	if err != nil {
		return nil, errors.Join(err, s.Close())
	}
	// Ends a line a crash cut short, so that it does not spoil the next one.
	if b, err := os.ReadFile(s.minutes()); err == nil && len(b) > 0 && b[len(b)-1] != '\n' {
		if err := home.Append(s.minutes(), nil); err != nil {
			return nil, errors.Join(err, s.Close())
		}
	}
	ms, err := read(s.minutes())
	if err != nil {
		return nil, errors.Join(err, s.Close())
	}
	if len(ms) > 0 {
		s.Ended = time.Unix(ms[len(ms)-1].End, 0)
	}
	return s, nil
}

func (s *Store) Close() error { return s.lock.Close() }

func (s *Store) minutes() string { return filepath.Join(s.dir, "minutes.jsonl") }
func (s *Store) days() string    { return filepath.Join(s.dir, "days.jsonl") }

// Save adds a minute. Once an hour it trims what is old and turns the finished
// days into one line each.
func (s *Store) Save(p Period) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if s.torn {
		// Ends the cut line; an empty one is skipped like it.
		if err := home.Append(s.minutes(), nil); err != nil {
			return err
		}
		s.torn = false
	}
	if err := home.Append(s.minutes(), b); err != nil {
		s.torn = true
		return err
	}
	// Hourly, not daily, so that no minute stays much past its 48 hours.
	newHour := s.Ended.Unix()/3600 != p.End/3600
	if newHour || size(s.minutes())+size(s.days()) > s.maxSize {
		if err := s.compact(time.Unix(p.End, 0)); err != nil {
			return err // Ended stays, so the next minute tries again
		}
	}
	s.Ended = time.Unix(p.End, 0)
	return nil
}

func (s *Store) compact(now time.Time) error {
	ms, err := read(s.minutes())
	if err != nil {
		return err
	}
	ds, err := read(s.days())
	if err != nil {
		return err
	}
	today := now.UTC().Truncate(24 * time.Hour)
	for _, d := range rollup(ms) {
		if day(d).Before(today) && !slices.ContainsFunc(ds, func(o Period) bool { return day(o).Equal(day(d)) }) {
			ds = append(ds, d)
		}
	}
	old := func(keep time.Duration) func(Period) bool {
		return func(p Period) bool { return now.Sub(time.Unix(p.End, 0)) > keep }
	}
	ds, ms = slices.DeleteFunc(ds, old(keepDays)), slices.DeleteFunc(ms, old(keepMinutes))
	db, mb := lines(ds), lines(ms)
	for int64(len(db)+len(mb)) > s.maxSize && len(ms)+len(ds) > 0 {
		// The oldest detail first: a day's sum says more than its minutes.
		if len(ms) > 0 {
			ms = ms[len(ms)/8+1:]
			mb = lines(ms)
		} else {
			ds = ds[len(ds)/8+1:]
			db = lines(ds)
		}
	}
	// Days first: a crash in between repeats work instead of losing a day.
	if err := home.Write(s.days(), db); err != nil {
		return err
	}
	return home.Write(s.minutes(), mb)
}

// Load reads up to now-back days, one period per UTC day, today's included.
func Load(dir string, now time.Time, back int) ([]Period, error) {
	s := Store{dir: dir}
	// The writer replaces the days before it trims the minutes, so reading the
	// other way round finds every day in at least one of them.
	ms, err := read(s.minutes())
	if err != nil {
		return nil, err
	}
	ds, err := read(s.days())
	if err != nil {
		return nil, err
	}
	for _, d := range rollup(ms) {
		if !slices.ContainsFunc(ds, func(o Period) bool { return day(o).Equal(day(d)) }) {
			ds = append(ds, d)
		}
	}
	first := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-back)
	return slices.DeleteFunc(ds, func(p Period) bool { return day(p).Before(first) }), nil
}

// ReadKey returns the key the hashes were made with.
func ReadKey(dir string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, "key")) }

// read skips lines that do not parse, so one torn line hides nothing else.
func read(path string) ([]Period, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []Period
	for line := range bytes.Lines(b) {
		var p Period
		if json.Unmarshal(line, &p) == nil && p.End > 0 {
			out = append(out, p)
		}
	}
	return out, err
}

func lines(ps []Period) []byte {
	var b bytes.Buffer
	for _, p := range ps {
		// Numbers and strings only: encoding cannot fail.
		_ = json.NewEncoder(&b).Encode(p)
	}
	return b.Bytes()
}

func size(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}
