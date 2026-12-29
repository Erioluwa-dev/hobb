// Package actionlog reads hobb's action history.
package actionlog

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"time"
)

type Action struct {
	Time    time.Time `json:"time"`
	Type    string    `json:"type"`
	Action  string    `json:"action"`
	Session string    `json:"session"`
	Text    string    `json:"text"`
}

type Log struct {
	All []Action
	Bad int
}

// Read returns older entries first.
func Read(path string) (Log, error) {
	var l Log
	for _, p := range []string{path + ".1", path} {
		b, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return l, err
		}
		for line := range bytes.SplitSeq(bytes.TrimSpace(b), []byte("\n")) {
			var a Action
			switch {
			case len(line) == 0:
			case json.Unmarshal(line, &a) != nil:
				l.Bad++
			default:
				l.All = append(l.All, a)
			}
		}
	}
	return l, nil
}
