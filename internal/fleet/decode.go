package fleet

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// Decode rejects ambiguous fields before a missing queue count can look like zero.
func Decode(line []byte) (Snapshot, error) {
	var s Snapshot
	d := json.NewDecoder(bytes.NewReader(line))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return s, fmt.Errorf("expected a snapshot object")
	}
	required := map[string]any{
		"host": &s.Host, "at": &s.At, "memory_free_bytes": &s.Memory, "memory_total_bytes": &s.Total,
		"cpus_free": &s.Cores, "cpus": &s.CPUs, "waiting": &s.Waiting,
	}
	optional := map[string]any{"gpu_free_bytes": &s.GPUFree, "disk_read_bytes_per_sec": &s.DiskRead, "disk_write_bytes_per_sec": &s.DiskWrite}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return s, err
		}
		name, ok := key.(string)
		if !ok {
			return s, fmt.Errorf("expected a field name")
		}
		dst, needed := required[name]
		if !needed {
			dst = optional[name]
		}
		if dst == nil {
			return s, fmt.Errorf("unknown or repeated field %q", name)
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return s, err
		}
		if needed && string(raw) == "null" {
			return s, fmt.Errorf("null field %q", name)
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			return s, fmt.Errorf("%s: %w", name, err)
		}
		delete(required, name)
		delete(optional, name)
	}
	if _, err := d.Token(); err != nil {
		return s, err
	}
	if _, err := d.Token(); err != io.EOF {
		return s, fmt.Errorf("trailing data")
	}
	if len(required) > 0 {
		return s, fmt.Errorf("incomplete snapshot")
	}
	return s, nil
}
