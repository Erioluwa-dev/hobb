package fleet

import (
	"bytes"
	"context"
	"os/exec"
	"strconv"
	"time"
)

const (
	nvidiaSMITimeout   = 2 * time.Second
	nvidiaSMIWaitDelay = 100 * time.Millisecond
)

var nvidiaSMIOutput = func(ctx context.Context) ([]byte, error) {
	return nvidiaSMICommand(ctx).Output()
}

func nvidiaSMICommand(ctx context.Context) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=memory.free", "--format=csv,noheader,nounits")
	cmd.WaitDelay = nvidiaSMIWaitDelay
	return cmd
}

func GPUAvailable() *uint64 {
	ctx, cancel := context.WithTimeout(context.Background(), nvidiaSMITimeout)
	defer cancel()
	out, err := nvidiaSMIOutput(ctx)
	if err != nil {
		return nil
	}
	return parseGPUFree(out)
}

func parseGPUFree(out []byte) *uint64 {
	var best uint64
	found := false
	for line := range bytes.Lines(out) {
		s := string(bytes.TrimSpace(line))
		if s == "" {
			continue
		}
		mib, err := strconv.ParseUint(s, 10, 64)
		if err != nil || mib > ^uint64(0)>>20 {
			return nil
		}
		if !found || mib > best {
			best, found = mib, true
		}
	}
	if !found {
		return nil
	}
	free := best << 20
	return &free
}
