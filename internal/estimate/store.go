package estimate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/home"
)

// Sample is one recorded run of a command type. It holds numbers and outcomes
// only; arguments, paths and environment values are never stored.
type Sample struct {
	Peak     uint64        `json:"peak"`
	Reserved uint64        `json:"reserved"`
	Cap      uint64        `json:"cap"`
	CPU      time.Duration `json:"cpu"`
	Elapsed  time.Duration `json:"elapsed"`
	Success  bool          `json:"success"`
	Capped   bool          `json:"capped"`
}

// Key returns the stable lookup key for a command in dir. The key covers the
// absolute cleaned working directory, the allowlisted command type and the
// explicitly selected cache state; raw arguments and paths are never kept.
func Key(dir string, args []string, cache string) (string, error) {
	if dir == "" || strings.ContainsRune(dir, 0) {
		return "", errors.New("estimate: a command needs a working directory")
	}
	switch cache {
	case "unknown", "cold", "warm":
	default:
		return "", errors.New("estimate: unknown cache state")
	}
	kind, err := commandType(args)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("estimate: resolve working directory: %w", redactError(err))
	}
	cleaned := filepath.Clean(abs)

	sum := sha256.Sum256([]byte("hobb-estimate-v1\x00" + cleaned + "\x00" + kind + "\x00" + cache))
	return hex.EncodeToString(sum[:]), nil
}

func commandType(args []string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("estimate: no command was given")
	}
	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return "", errors.New("estimate: command contains a NUL byte")
		}
	}
	switch args[0] {
	case "go", "cargo":
		if len(args) < 2 {
			return "", fmt.Errorf("estimate: unsupported %s command", args[0])
		}
		switch args[1] {
		case "test", "build":
			return args[0] + " " + args[1], nil
		}
		return "", fmt.Errorf("estimate: unsupported %s subcommand", args[0])
	case "npm":
		if len(args) < 2 {
			return "", errors.New("estimate: unsupported npm command")
		}
		switch args[1] {
		case "test":
			return "npm test", nil
		case "run":
			if len(args) >= 3 && (args[2] == "build" || args[2] == "test") {
				return "npm run " + args[2], nil
			}
		}
		return "", errors.New("estimate: unsupported npm command")
	case "yarn":
		if len(args) < 2 {
			return "", errors.New("estimate: unsupported yarn command")
		}
		switch args[1] {
		case "test", "build":
			return "yarn " + args[1], nil
		case "run":
			if len(args) >= 3 && args[2] == "build" {
				return "yarn run build", nil
			}
		}
		return "", errors.New("estimate: unsupported yarn command")
	case "pnpm":
		if len(args) < 2 {
			return "", errors.New("estimate: unsupported pnpm command")
		}
		switch args[1] {
		case "test", "build":
			return "pnpm " + args[1], nil
		case "run":
			if len(args) >= 3 && args[2] == "build" {
				return "pnpm run build", nil
			}
		}
		return "", errors.New("estimate: unsupported pnpm command")
	case "bun":
		if len(args) < 2 {
			return "", errors.New("estimate: unsupported bun command")
		}
		switch args[1] {
		case "test":
			return "bun test", nil
		case "run":
			if len(args) >= 3 && args[2] == "build" {
				return "bun run build", nil
			}
		}
		return "", errors.New("estimate: unsupported bun command")
	}
	return "", errors.New("estimate: unsupported command")
}

const (
	maxHistory = 64
	lockWait   = 5 * time.Second
)

// Record adds one sample to key's bounded history. The history keeps the
// latest maxHistory samples, is updated under an exclusive lock and is
// replaced atomically inside hobb's private state folder.
func Record(key string, s Sample) error {
	path, err := dataPath(key)
	if err != nil {
		return err
	}
	lock, err := home.TryLock(path, lockWait)
	if err != nil {
		return fmt.Errorf("estimate: lock history: %w", redactError(err))
	}
	defer lock.Close()

	all, err := readSamples(path)
	if err != nil {
		return err
	}
	all = append(all, s)
	if len(all) > maxHistory {
		all = all[len(all)-maxHistory:]
	}
	var buf bytes.Buffer
	for _, sample := range all {
		line, err := json.Marshal(sample)
		if err != nil {
			return err
		}
		if _, err := buf.Write(append(line, '\n')); err != nil {
			return err
		}
	}
	if err := saveHistory(path, buf.Bytes()); err != nil {
		return fmt.Errorf("estimate: save history: %w", redactError(err))
	}
	return nil
}

// Load returns key's recorded samples, oldest first. It only reads; it never
// creates folders, lock files or history files.
func Load(key string) ([]Sample, error) {
	path, err := dataPath(key)
	if err != nil {
		return nil, err
	}
	return readSamples(path)
}

func dataPath(key string) (string, error) {
	if !validKey(key) {
		return "", errors.New("estimate: invalid history key")
	}
	dir, err := home.File("estimate")
	if err != nil {
		return "", fmt.Errorf("estimate: locate state folder: %w", redactError(err))
	}
	return filepath.Join(dir, key+".jsonl"), nil
}

func redactError(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s: %w", pe.Op, pe.Err)
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return fmt.Errorf("%s: %w", le.Op, le.Err)
	}
	return err
}

func validKey(key string) bool {
	if len(key) != 64 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func readSamples(path string) ([]Sample, error) {
	b, err := readHistoryFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("estimate: read history: %w", redactError(err))
	}
	var out []Sample
	lineNo := 0
	for line := range bytes.Lines(b) {
		lineNo++
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		s, err := parseSample(line)
		if err != nil {
			return nil, fmt.Errorf("estimate: history line %d is malformed", lineNo)
		}
		out = append(out, s)
	}
	return out, nil
}

func parseSample(line []byte) (Sample, error) {
	if len(line) == 0 || line[0] != '{' {
		return Sample{}, errors.New("history line is not a sample object")
	}
	var wire struct {
		Peak     *uint64        `json:"peak"`
		Reserved *uint64        `json:"reserved"`
		Cap      *uint64        `json:"cap"`
		CPU      *time.Duration `json:"cpu"`
		Elapsed  *time.Duration `json:"elapsed"`
		Success  *bool          `json:"success"`
		Capped   *bool          `json:"capped"`
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return Sample{}, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return Sample{}, errors.New("history line has trailing data")
	}
	if wire.Peak == nil || wire.Reserved == nil || wire.Cap == nil ||
		wire.CPU == nil || wire.Elapsed == nil || wire.Success == nil || wire.Capped == nil {
		return Sample{}, errors.New("history line is missing a required field")
	}
	return Sample{
		Peak:     *wire.Peak,
		Reserved: *wire.Reserved,
		Cap:      *wire.Cap,
		CPU:      *wire.CPU,
		Elapsed:  *wire.Elapsed,
		Success:  *wire.Success,
		Capped:   *wire.Capped,
	}, nil
}
