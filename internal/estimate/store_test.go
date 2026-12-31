package estimate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestKeyProjectsCleanedCwdTypeAndCache(t *testing.T) {
	dir := t.TempDir()
	args := []string{"go", "test", "./..."}

	key, err := Key(dir, args, "cold")
	if err != nil {
		t.Fatalf("Key: %v", err)
	}
	if len(key) != 64 || strings.Trim(key, "0123456789abcdef") != "" {
		t.Fatalf("key = %q, want 64 lowercase hex characters", key)
	}
	if strings.Contains(key, dir) || strings.Contains(key, "go test") {
		t.Fatalf("key %q leaks the raw cwd or arguments", key)
	}

	same, err := Key(dir+string(os.PathSeparator)+".", []string{"go", "test", "-race", "./..."}, "cold")
	if err != nil {
		t.Fatalf("Key with cleaned form: %v", err)
	}
	if same != key {
		t.Fatalf("same cwd cleaned and same command type/cache got %q, want %q", same, key)
	}

	t.Chdir(dir)
	rel, err := Key("sub"+string(os.PathSeparator)+"..", args, "cold")
	if err != nil {
		t.Fatalf("Key with relative cwd: %v", err)
	}
	if rel != key {
		t.Fatalf("relative cwd resolved to a different key: %q != %q", rel, key)
	}

	otherCache, err := Key(dir, args, "warm")
	if err != nil {
		t.Fatalf("Key warm: %v", err)
	}
	if otherCache == key {
		t.Fatal("different cache selection must produce a different key")
	}

	otherDir := t.TempDir()
	if k, err := Key(otherDir, args, "cold"); err != nil || k == key {
		t.Fatalf("different cwd got key %q, want it different from %q (err=%v)", k, key, err)
	}

	if k, err := Key(dir, []string{"go", "build", "./..."}, "cold"); err != nil || k == key {
		t.Fatalf("different command type got key %q, want it different from %q (err=%v)", k, key, err)
	}
}

func TestKeyAllowsOnlySafeCommandTypes(t *testing.T) {
	dir := t.TempDir()
	allowed := [][]string{
		{"go", "test"},
		{"go", "test", "-race", "./..."},
		{"go", "build", "./cmd/..."},
		{"cargo", "test"},
		{"cargo", "build", "--release"},
		{"npm", "test"},
		{"npm", "run", "build"},
		{"npm", "run", "test"},
		{"yarn", "test"},
		{"yarn", "build"},
		{"pnpm", "test"},
		{"pnpm", "build"},
		{"pnpm", "run", "build"},
		{"bun", "test"},
		{"bun", "run", "build"},
	}
	for _, args := range allowed {
		if _, err := Key(dir, args, "unknown"); err != nil {
			t.Errorf("Key(%q, unknown) = error %v, want allowed", args, err)
		}
	}
}

func TestKeyRejectsUnknowns(t *testing.T) {
	dir := t.TempDir()
	unknownArgs := [][]string{
		nil,
		{},
		{"go"},
		{"go", "run", "."},
		{"go", "vet", "./..."},
		{"cargo", "run"},
		{"cargo", "publish"},
		{"npm", "install"},
		{"npm", "start"},
		{"npm", "run", "dev"},
		{"npm", "run"},
		{"bash", "-c", "go test ./..."},
		{"/usr/bin/go", "test", "./..."},
		{"gm", "test"},
		{"go", "test\x00"},
	}
	for _, args := range unknownArgs {
		if _, err := Key(dir, args, "cold"); err == nil {
			t.Errorf("Key(%q, cold) succeeded, want rejection", args)
		}
	}

	for _, cache := range []string{"", "hot", "COLD", "coldish"} {
		if _, err := Key(dir, []string{"go", "test"}, cache); err == nil {
			t.Errorf("Key with cache %q succeeded, want rejection", cache)
		}
	}

	if _, err := Key("", []string{"go", "test"}, "cold"); err == nil {
		t.Error("Key with empty cwd succeeded, want rejection")
	}
}

func mustKey(t *testing.T, dir string, args []string, cache string) string {
	t.Helper()
	k, err := Key(dir, args, cache)
	if err != nil {
		t.Fatalf("Key: %v", err)
	}
	return k
}

func TestRecordLoadRoundTripAndBoundToLatest64(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	key := mustKey(t, t.TempDir(), []string{"go", "test", "./..."}, "cold")

	empty, err := Load(key)
	if err != nil {
		t.Fatalf("Load missing: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("Load missing returned %d samples, want 0", len(empty))
	}

	for i := 0; i < 70; i++ {
		s := Sample{
			Peak:     uint64(100 + i),
			Reserved: uint64(200 + i),
			Cap:      uint64(300 + i),
			CPU:      time.Duration(i+1) * time.Millisecond,
			Elapsed:  time.Duration(i+2) * time.Second,
			Success:  i%2 == 0,
			Capped:   i%3 == 0,
		}
		if err := Record(key, s); err != nil {
			t.Fatalf("Record %d: %v", i, err)
		}
	}

	got, err := Load(key)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(got) != 64 {
		t.Fatalf("Load returned %d samples, want bounded to latest 64", len(got))
	}
	if got[0].Peak != 106 || got[63].Peak != 169 {
		t.Fatalf("kept peaks %d..%d, want latest 106..169", got[0].Peak, got[63].Peak)
	}
	wantFirst := Sample{
		Peak: 106, Reserved: 206, Cap: 306,
		CPU: 7 * time.Millisecond, Elapsed: 8 * time.Second,
		Success: true, Capped: true,
	}
	if got[0] != wantFirst {
		t.Fatalf("first kept sample = %+v, want %+v", got[0], wantFirst)
	}

	other := mustKey(t, t.TempDir(), []string{"go", "test", "./..."}, "cold")
	if err := Record(other, Sample{Peak: 7}); err != nil {
		t.Fatalf("Record other key: %v", err)
	}
	again, err := Load(key)
	if err != nil || len(again) != 64 || again[0] != got[0] {
		t.Fatalf("recording another key changed this key's history: len=%d err=%v", len(again), err)
	}
}

func TestLoadDoesNotWrite(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	key := mustKey(t, t.TempDir(), []string{"cargo", "build"}, "warm")

	if _, err := Load(key); err != nil {
		t.Fatalf("Load missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "estimate")); !os.IsNotExist(err) {
		t.Fatalf("Load created the estimate folder: stat err = %v", err)
	}

	if err := Record(key, Sample{Peak: 42}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	entriesBefore, err := os.ReadDir(filepath.Join(home, "estimate"))
	if err != nil {
		t.Fatal(err)
	}
	filesBefore := map[string][]byte{}
	for _, e := range entriesBefore {
		p := filepath.Join(home, "estimate", e.Name())
		if !e.IsDir() {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			filesBefore[p] = b
		}
	}

	if _, err := Load(key); err != nil {
		t.Fatalf("Load after Record: %v", err)
	}
	entriesAfter, err := os.ReadDir(filepath.Join(home, "estimate"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesAfter) != len(entriesBefore) {
		t.Fatalf("Load changed entries from %d to %d", len(entriesBefore), len(entriesAfter))
	}
	for _, e := range entriesAfter {
		p := filepath.Join(home, "estimate", e.Name())
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != string(filesBefore[p]) {
			t.Fatalf("Load modified %s", p)
		}
	}
}

func TestRecordAndLoadRejectInvalidKeys(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	bad := []string{
		"",
		"../escape",
		"not-a-key",
		strings.Repeat("a", 63),
		strings.Repeat("A", 64),
		strings.Repeat("g", 64),
	}
	for _, k := range bad {
		if err := Record(k, Sample{Peak: 1}); err == nil {
			t.Errorf("Record(%q) succeeded, want rejection", k)
		}
		if _, err := Load(k); err == nil {
			t.Errorf("Load(%q) succeeded, want rejection", k)
		}
	}
}

func TestRecordConcurrentIsLockedBoundedAndAtomic(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	key := mustKey(t, t.TempDir(), []string{"npm", "run", "build"}, "unknown")

	const writers, each = 12, 15
	total := writers * each
	errs := make(chan error, writers+1)
	done := make(chan struct{})
	var writerWG, readerWG sync.WaitGroup
	for w := 0; w < writers; w++ {
		writerWG.Add(1)
		go func(w int) {
			defer writerWG.Done()
			for j := 0; j < each; j++ {
				peak := uint64(w*each + j + 1)
				s := Sample{
					Peak:     peak,
					Reserved: peak * 2,
					Cap:      peak * 3,
					CPU:      time.Duration(peak) * time.Millisecond,
					Elapsed:  time.Duration(peak) * time.Second,
					Success:  peak%2 == 0,
					Capped:   false,
				}
				if err := Record(key, s); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}

	readerWG.Add(1)
	go func() {
		defer readerWG.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			got, err := Load(key)
			if err != nil {
				errs <- err
				return
			}
			if len(got) > 64 {
				errs <- errTooMany(len(got))
				return
			}
			for _, s := range got {
				if s.Reserved != s.Peak*2 || s.Cap != s.Peak*3 ||
					s.CPU != time.Duration(s.Peak)*time.Millisecond ||
					s.Elapsed != time.Duration(s.Peak)*time.Second {
					errs <- errTornSample
					return
				}
			}
		}
	}()

	finished := make(chan struct{})
	go func() {
		writerWG.Wait()
		close(done)
		readerWG.Wait()
		close(errs)
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(20 * time.Second):
		t.Fatal("concurrent recording timed out")
	}

	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	got, err := Load(key)
	if err != nil {
		t.Fatalf("final Load: %v", err)
	}
	if len(got) != 64 {
		t.Fatalf("final history has %d samples, want 64", len(got))
	}
	seen := map[uint64]bool{}
	for _, s := range got {
		if s.Peak == 0 || s.Peak > uint64(total) {
			t.Fatalf("peak %d outside 1..%d", s.Peak, total)
		}
		if seen[s.Peak] {
			t.Fatalf("duplicate sample peak %d", s.Peak)
		}
		seen[s.Peak] = true
	}
}

type testError string

func (e testError) Error() string { return string(e) }

const (
	errTornSample = testError("observed a torn sample during concurrent recording")
)

func errTooMany(n int) error {
	return fmt.Errorf("Load returned %d samples, want at most 64", n)
}

func TestKeyErrorsRedactRawInputs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cwd-secret-abc123")
	const (
		argSecret   = "arg-secret-xyz789"
		pathSecret  = "/opt/secret-tool/bin/go"
		cacheSecret = "cache-secret-qwerty"
	)
	secrets := []string{argSecret, pathSecret, cacheSecret, dir}
	cases := []struct {
		name  string
		args  []string
		cache string
	}{
		{"unknown command", []string{"bash", "-c", argSecret}, "cold"},
		{"unknown command path", []string{pathSecret, "test"}, "cold"},
		{"unknown subcommand", []string{"go", argSecret}, "cold"},
		{"unknown npm run script", []string{"npm", "run", argSecret}, "cold"},
		{"unknown cache", []string{"go", "test"}, cacheSecret},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Key(dir, c.args, c.cache)
			if err == nil {
				t.Fatal("Key succeeded, want rejection")
			}
			for _, secret := range secrets {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error %q leaks raw input %q", err.Error(), secret)
				}
			}
		})
	}
}

func TestKeyErrorDoesNotLeakInvalidKey(t *testing.T) {
	t.Setenv("HOBB_HOME", t.TempDir())
	secret := "../secret-key-value"
	if err := Record(secret, Sample{Peak: 1}); err == nil {
		t.Fatal("Record succeeded, want rejection")
	} else if strings.Contains(err.Error(), secret) {
		t.Fatalf("Record error %q leaks raw key %q", err.Error(), secret)
	}
	if _, err := Load(secret); err == nil {
		t.Fatal("Load succeeded, want rejection")
	} else if strings.Contains(err.Error(), secret) {
		t.Fatalf("Load error %q leaks raw key %q", err.Error(), secret)
	}
}

func TestLoadAndRecordRejectMissingOrNullRequiredFields(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home-secret-path")
	t.Setenv("HOBB_HOME", home)
	key := mustKey(t, t.TempDir(), []string{"go", "test", "./..."}, "cold")
	path := filepath.Join(home, "estimate", key+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(Sample{
		Peak: 128 << 20, Reserved: 256 << 20, Cap: 512 << 20,
		CPU: time.Second, Elapsed: 2 * time.Second, Success: true, Capped: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	var full map[string]any
	if err := json.Unmarshal(encoded, &full); err != nil {
		t.Fatal(err)
	}
	required := []string{"peak", "reserved", "cap", "cpu", "elapsed", "success", "capped"}
	lineFor := func(m map[string]any) string {
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cases := map[string]string{
		"empty object": "{}\n",
	}
	for _, field := range required {
		missing := map[string]any{}
		for k, v := range full {
			if k != field {
				missing[k] = v
			}
		}
		cases["missing "+field] = lineFor(missing) + "\n"
		nulled := map[string]any{}
		for k, v := range full {
			nulled[k] = v
		}
		nulled[field] = nil
		cases["null "+field] = lineFor(nulled) + "\n"
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(key); err == nil {
				t.Fatalf("Load succeeded on %s, want an error", strings.TrimSpace(body))
			} else if strings.Contains(err.Error(), home) {
				t.Fatalf("Load error %q leaks %q", err.Error(), home)
			}
			if err := Record(key, Sample{Peak: 999}); err == nil {
				t.Fatalf("Record succeeded on %s, want an error", strings.TrimSpace(body))
			} else if strings.Contains(err.Error(), home) {
				t.Fatalf("Record error %q leaks %q", err.Error(), home)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != body {
				t.Fatalf("malformed history was rewritten:\nbefore %q\nafter  %q", body, string(got))
			}
		})
	}
}

func TestLoadAndRecordFailOnMalformedOrTruncatedHistory(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home-secret-path")
	t.Setenv("HOBB_HOME", home)
	key := mustKey(t, t.TempDir(), []string{"go", "test", "./..."}, "cold")
	path := filepath.Join(home, "estimate", key+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(Sample{Peak: 123, Success: true})
	if err != nil {
		t.Fatal(err)
	}
	const lineSecret = "raw-secret-in-corrupt-line"
	cases := map[string]string{
		"garbage line":            string(line) + "\nnot-json-" + lineSecret + "\n",
		"truncated later line":    string(line) + "\n{\"peak\":12",
		"truncated only line":     string(line[:len(line)-4]),
		"trailing garbage":        string(line) + " " + lineSecret + "\n",
		"unknown field":           string(line) + "\n{\"peak\":1,\"raw\":\"" + lineSecret + "\"}\n",
		"null sample":             "null\n",
		"truncated trailing json": string(line) + "\n" + string(line[:6]),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(key); err == nil {
				t.Fatal("Load succeeded on corrupt history, want an error")
			} else {
				for _, leak := range []string{home, lineSecret} {
					if strings.Contains(err.Error(), leak) {
						t.Fatalf("Load error %q leaks %q", err.Error(), leak)
					}
				}
			}
			if err := Record(key, Sample{Peak: 999}); err == nil {
				t.Fatal("Record succeeded on corrupt history, want an error")
			} else {
				for _, leak := range []string{home, lineSecret} {
					if strings.Contains(err.Error(), leak) {
						t.Fatalf("Record error %q leaks %q", err.Error(), leak)
					}
				}
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != body {
				t.Fatalf("corrupt history was rewritten:\nbefore %q\nafter  %q", body, string(got))
			}
		})
	}
}
