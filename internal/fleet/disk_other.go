//go:build !linux

package fleet

func DiskRate() (*uint64, *uint64) {
	return nil, nil
}
