//go:build linux

package estimate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreNeverPersistsRawPathsArgsOrEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	const secretEnv = "env-secret-qwerty-987"
	t.Setenv("HOBB_TEST_SECRET", secretEnv)

	project := filepath.Join(t.TempDir(), "project-secret-abc123")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"go", "test", "-run", "arg-secret-xyz789", "./..."}
	key, err := Key(project, args, "warm")
	if err != nil {
		t.Fatalf("Key: %v", err)
	}
	if err := Record(key, Sample{Peak: 128 << 20, Reserved: 256 << 20, Cap: 512 << 20, Success: true}); err != nil {
		t.Fatalf("Record: %v", err)
	}

	storeDir := filepath.Join(home, "estimate")
	if st, err := os.Stat(storeDir); err != nil {
		t.Fatal(err)
	} else if st.Mode().Perm() != 0o700 {
		t.Fatalf("store dir mode = %o, want 700", st.Mode().Perm())
	}

	forbidden := []string{project, "project-secret-abc123", "arg-secret-xyz789", secretEnv, "go test"}
	allowedFields := map[string]bool{
		"peak": true, "reserved": true, "cap": true,
		"cpu": true, "elapsed": true, "success": true, "capped": true,
	}
	var sawData bool
	err = filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		for _, secret := range forbidden {
			if strings.Contains(path, secret) {
				t.Fatalf("file name %q leaks %q", path, secret)
			}
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		if st.Mode().Perm()&0o077 != 0 {
			t.Fatalf("file %s mode = %o, want private", path, st.Mode().Perm())
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, secret := range forbidden {
			if strings.Contains(string(body), secret) {
				t.Fatalf("file %s leaks %q", path, secret)
			}
		}
		if !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		sawData = true
		for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
			if line == "" {
				continue
			}
			var fields map[string]any
			if err := json.Unmarshal([]byte(line), &fields); err != nil {
				t.Fatalf("stored line is not JSON: %v", err)
			}
			if len(fields) != len(allowedFields) {
				t.Fatalf("stored fields = %v, want only %v", fields, allowedFields)
			}
			for name, v := range fields {
				if !allowedFields[name] {
					t.Fatalf("stored unexpected field %q", name)
				}
				switch v.(type) {
				case float64, bool:
				default:
					t.Fatalf("stored field %q has non-number/bool value %T", name, v)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sawData {
		t.Fatal("no stored sample file was found")
	}
}
