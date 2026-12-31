package fleet

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestGPUAvailable(t *testing.T) {
	orig := nvidiaSMIOutput
	t.Cleanup(func() { nvidiaSMIOutput = orig })
	cases := []struct {
		name string
		out  string
		err  error
		want *uint64
	}{
		{"largest", "512\n4096\n1024\n", nil, ptr(uint64(4096 << 20))},
		{"single", "  2048 \n", nil, ptr(uint64(2048 << 20))},
		{"empty", "", nil, nil},
		{"blank", "\n\n", nil, nil},
		{"bad", "4096\nN/A\n", nil, nil},
		{"negative", "-1\n", nil, nil},
		{"error", "4096\n", errors.New("missing"), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			nvidiaSMIOutput = func(context.Context) ([]byte, error) {
				return []byte(c.out), c.err
			}
			got := GPUAvailable()
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %v want %v", got, c.want)
			}
		})
	}
}

func TestNvidiaSMICommandFixedArgs(t *testing.T) {
	cmd := nvidiaSMICommand(context.Background())
	want := []string{"nvidia-smi", "--query-gpu=memory.free", "--format=csv,noheader,nounits"}
	if !reflect.DeepEqual(cmd.Args, want) {
		t.Fatalf("args = %q want %q", cmd.Args, want)
	}
}

func ptr[T any](v T) *T { return &v }

func TestNvidiaSMICommandHasShortWaitDelay(t *testing.T) {
	cmd := nvidiaSMICommand(context.Background())
	if cmd.WaitDelay <= 0 || cmd.WaitDelay > time.Second {
		t.Fatalf("WaitDelay = %v, want short positive delay", cmd.WaitDelay)
	}
}
