//go:build !linux

package govern

import (
	"errors"

	"github.com/Erioluwa-dev/hobb/internal/activity"
)

var errLinux = errors.New("this needs Linux")

func Admit(int32, string) (Admission, error) { return Admission{}, errLinux }
func ReleaseLease(string) (Release, error)   { return Release{}, errLinux }
func ReadMachine() (Machine, error)          { return Machine{}, errLinux }
func List() ([]Record, error)                { return nil, errLinux }
func ListAuto() ([]Record, error)            { return nil, errLinux }
func UndoAuto(string) ([]string, error)      { return nil, errLinux }
func cgroup(int32) string                    { return "" }
func Undo(string) ([]string, error)          { return nil, errLinux }
func Plan(activity.Session, activity.Job, uint64, int, int) (Record, error) {
	return Record{}, errLinux
}
func Apply(activity.Session, activity.Job, uint64, int, int) (Record, error) {
	return Record{}, errLinux
}
func ApplyAuto(activity.Session, activity.Job, uint64) (Record, error) {
	return Record{}, errLinux
}
