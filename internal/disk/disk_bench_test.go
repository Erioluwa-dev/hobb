package disk

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkScan(b *testing.B) {
	root := b.TempDir()
	const dirs, perDir = 20, 100
	data := []byte("benchmark payload")
	files := 0
	for d := 0; d < dirs; d++ {
		dir := filepath.Join(root, fmt.Sprintf("d%02d", d))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		for n := 0; n < perDir; n++ {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%02d", n)), data, 0o644); err != nil {
				b.Fatal(err)
			}
			files++
		}
	}
	// Include hardlinks so the benchmark exercises account grouping too.
	for n := 10; n < 20; n++ {
		from := filepath.Join(root, "d00", fmt.Sprintf("f%02d", n))
		to := filepath.Join(root, "d01", fmt.Sprintf("h%02d", n))
		if err := os.Link(from, to); err != nil {
			b.Fatal(err)
		}
		files++
	}
	p := Project{Root: root, Worktrees: []Worktree{{root, "main"}}}
	opt := Options{Workers: 1}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		u, s := Scan(p, opt)
		if s.Files != files || u.Total != int64(files-10)*int64(len(data)) {
			b.Fatalf("files %d total %d", s.Files, u.Total)
		}
	}
}
