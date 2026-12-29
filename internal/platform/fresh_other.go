//go:build !linux

package platform

// Fresh always asks for the full snapshot on platforms without a cheap
// process table reader.
func Fresh(since int64, agentPid int32, agentCreated int64) (bool, error) {
	return true, nil
}
