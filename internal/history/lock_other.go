//go:build !linux

package history

import (
	"errors"
	"os"
)

func lock(string) (*os.File, error) { return nil, errors.New("history needs Linux") }
