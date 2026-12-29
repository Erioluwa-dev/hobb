//go:build !linux

package source

import (
	"errors"
	"github.com/Erioluwa-dev/hobb/internal/top"
)

type Source struct{}

func New(func(string)) *Source          { return &Source{} }
func (*Source) Look() (top.Look, error) { return top.Look{}, errors.New("hobb top needs Linux") }
