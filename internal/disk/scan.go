package disk

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/Erioluwa-dev/hobb/internal/gitinfo"
	"github.com/Erioluwa-dev/hobb/internal/pathkey"
)

type Worktree struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
}

type Project struct {
	Root      string
	Worktrees []Worktree
}

// Resolve maps each path to the project holding it, with every worktree git
// knows of. A path outside any repo is searched one level down for repos.
// Problems with one path are warnings so the other paths still get measured.
func Resolve(paths []string, warn func(string)) []Project {
	var projects []Project
	seen := map[string]bool{}
	addRepo := func(dir string) (bool, error) {
		list, err := gitinfo.Worktrees(dir)
		if err != nil || list == nil {
			return false, err
		}
		key := pathkey.Of(list[0].Path)
		if seen[key] {
			return true, nil
		}
		seen[key] = true
		p := Project{Root: list[0].Path}
		for _, e := range list {
			if e.Bare {
				continue
			}
			if st, err := os.Stat(e.Path); err != nil || !st.IsDir() {
				warn(fmt.Sprintf("worktree %s is missing on disk, skipped", e.Path))
				continue
			}
			p.Worktrees = append(p.Worktrees, Worktree{Path: e.Path, Branch: branchLabel(e)})
		}
		projects = append(projects, p)
		return true, nil
	}
	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			warn(fmt.Sprintf("%s: %v", path, err))
			continue
		}
		found, err := addRepo(abs)
		if err != nil {
			warn(err.Error())
			continue
		}
		if found {
			continue
		}
		ents, err := os.ReadDir(abs)
		if err != nil {
			warn(fmt.Sprintf("%s is not in a git repo and cannot be listed: %v", abs, err))
			continue
		}
		any := false
		for _, e := range ents {
			info, err := e.Info()
			if err != nil || !info.IsDir() || isLink(info) {
				continue
			}
			ok, err := addRepo(filepath.Join(abs, e.Name()))
			if err != nil {
				warn(err.Error())
			}
			any = any || ok
		}
		if !any {
			warn(fmt.Sprintf("no git repo at or one level under %s", abs))
		}
	}
	return projects
}

func branchLabel(e gitinfo.WorktreeEntry) string {
	if e.Detached || e.Branch == "" {
		return "(detached)"
	}
	return e.Branch
}

type Options struct {
	// CacheDir holds the identity caches; empty disables caching. Unix never
	// caches, because its directory listings already carry identities.
	CacheDir string
	Workers  int
	Warn     func(string)
}

type Stats struct {
	Files          int `json:"files"`
	Lookups        int `json:"identity_lookups"`
	CacheHits      int `json:"identity_cache_hits"`
	Skipped        int `json:"skipped_dirs"`
	IdentityErrors int `json:"identity_errors"`
}

func (s *Stats) Add(o Stats) {
	s.Files += o.Files
	s.Lookups += o.Lookups
	s.CacheHits += o.CacheHits
	s.Skipped += o.Skipped
	s.IdentityErrors += o.IdentityErrors
}

type WorktreeUsage struct {
	Worktree
	Usage
}

type ProjectUsage struct {
	Root      string          `json:"project"`
	Worktrees []WorktreeUsage `json:"worktrees"`
	// Total counts each file once across all worktrees.
	Total int64 `json:"total_bytes"`
}

// maxIdentityWarnings bounds stderr noise: a locked-down tree can fail on
// every file, and the count in Stats still tells the whole story.
const maxIdentityWarnings = 5

type lookup struct {
	file  int
	id    FileID
	links uint32
}

type job struct {
	path string
	l    *lookup
}

type cacheRef struct {
	dir, name string
	file      int
}

// Scan walks every worktree of p at once and accounts the files.
func Scan(p Project, opt Options) (ProjectUsage, Stats) {
	var mu sync.Mutex
	warn := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		opt.Warn(s)
	}
	workers := opt.Workers
	if workers <= 0 {
		workers = max(8, 2*runtime.NumCPU())
	}

	jobs := make(chan job, 4096)
	var idErrs atomic.Int64
	var pool sync.WaitGroup
	// Workers start with the first file that needs a lookup of its own.
	startWorkers := sync.OnceFunc(func() {
		for range workers {
			pool.Go(func() {
				for j := range jobs {
					id, links, err := identify(j.path)
					if err != nil {
						if idErrs.Add(1) <= maxIdentityWarnings {
							warn(fmt.Sprintf("%v (counted as unlinked)", err))
						}
						continue
					}
					j.l.id, j.l.links = id, links
				}
			})
		}
	})

	others := map[string]bool{}
	for _, wt := range p.Worktrees {
		others[pathkey.Of(filepath.Clean(wt.Path))] = true
	}
	walkers := make([]*walker, len(p.Worktrees))
	var wg sync.WaitGroup
	for i, wt := range p.Worktrees {
		w := &walker{idx: i, root: wt.Path, others: others, jobs: jobs, startWorkers: startWorkers, warn: warn, mtimes: map[string]int64{}}
		walkers[i] = w
		if opt.CacheDir != "" && !listingHasIdentity {
			w.cachePath = cacheFile(opt.CacheDir, wt.Path)
			c, err := loadCache(w.cachePath, wt.Path)
			if err != nil {
				warn(err.Error())
			}
			w.old = c
		}
		wg.Go(w.run)
	}
	wg.Wait()
	close(jobs)
	pool.Wait()

	var stats Stats
	lists := make([][]File, len(walkers))
	for i, w := range walkers {
		for _, l := range w.pending {
			w.files[l.file].ID, w.files[l.file].Links = l.id, l.links
		}
		lists[i] = w.files
		stats.Files += len(w.files)
		stats.Lookups += w.lookups
		stats.CacheHits += w.hits
		stats.Skipped += w.skipped
		if w.cachePath != "" {
			if err := w.saveCache(); err != nil {
				warn(err.Error())
			}
		}
	}
	stats.IdentityErrors = int(idErrs.Load())
	if n := stats.IdentityErrors; n > maxIdentityWarnings {
		warn(fmt.Sprintf("%d more files had no readable identity", n-maxIdentityWarnings))
	}

	per, total := account(len(p.Worktrees), lists...)
	out := ProjectUsage{Root: p.Root, Total: total}
	for i, wt := range p.Worktrees {
		out.Worktrees = append(out.Worktrees, WorktreeUsage{Worktree: wt, Usage: per[i]})
	}
	return out, stats
}

type walker struct {
	idx    int
	root   string
	others map[string]bool
	jobs   chan<- job
	// startWorkers must run before a send on jobs.
	startWorkers func()
	warn         func(string)
	cachePath    string
	old          identCache
	// mtimes holds directories listed completely; only those are cacheable.
	mtimes  map[string]int64
	files   []File
	refs    []cacheRef
	pending []*lookup
	skipped int
	lookups int
	hits    int
}

type pending struct {
	abs, rel string
	cat      Category
}

func (w *walker) run() {
	stack := []pending{{abs: w.root}}
	for len(stack) > 0 {
		d := stack[len(stack)-1]
		stack = append(stack[:len(stack)-1], w.dir(d)...)
	}
}

func (w *walker) skip(path string, err error) {
	w.skipped++
	w.warn(fmt.Sprintf("skipped %s: %v", path, err))
}

// dir lists one directory, queues identity lookups for its files and returns
// its subdirectories.
func (w *walker) dir(d pending) []pending {
	f, err := os.Open(d.abs)
	if err != nil {
		w.skip(d.abs, err)
		return nil
	}
	st, err := f.Stat()
	if err != nil {
		w.skip(d.abs, errors.Join(err, f.Close()))
		return nil
	}
	ents, err := f.ReadDir(-1)
	err = errors.Join(err, f.Close())
	complete := err == nil
	if !complete {
		w.skip(d.abs, err)
	}
	mtime := st.ModTime().UnixNano()
	cached, hit := w.old.Dirs[d.rel]
	hit = hit && complete && cached.Mtime == mtime
	if complete {
		w.mtimes[d.rel] = mtime
	}

	var subdirs []pending
	for _, e := range ents {
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			w.warn(fmt.Sprintf("%s: %v", filepath.Join(d.abs, e.Name()), err))
			continue
		}
		if isLink(info) {
			continue
		}
		name := e.Name()
		if info.IsDir() {
			abs := filepath.Join(d.abs, name)
			if w.others[pathkey.Of(abs)] {
				continue
			}
			subdirs = append(subdirs, pending{abs: abs, rel: filepath.Join(d.rel, name), cat: childCategory(d.cat, d.rel == "", name)})
			continue
		}
		idx := len(w.files)
		f := File{Worktree: w.idx, Size: info.Size(), Cat: d.cat}
		w.files = append(w.files, f)
		if w.cachePath != "" {
			w.refs = append(w.refs, cacheRef{dir: d.rel, name: name, file: idx})
		}
		if id, ok := cached.Files[name]; hit && ok {
			w.files[idx].ID, w.files[idx].Links = id.ID, id.Links
			w.hits++
			continue
		}
		w.lookups++
		if id, links, ok := identifyInfo(info); ok {
			w.files[idx].ID, w.files[idx].Links = id, links
			continue
		}
		w.startWorkers()
		l := &lookup{file: idx}
		w.pending = append(w.pending, l)
		w.jobs <- job{path: filepath.Join(d.abs, name), l: l}
	}
	return subdirs
}

// saveCache rebuilds the cache from this scan, which also drops directories
// that no longer exist, and skips the write when nothing changed.
func (w *walker) saveCache() error {
	c := identCache{Version: cacheVersion, Root: w.root, Dirs: map[string]dirIdents{}}
	for _, r := range w.refs {
		mtime, ok := w.mtimes[r.dir]
		f := w.files[r.file]
		if !ok || f.Links == 0 {
			continue
		}
		d, ok := c.Dirs[r.dir]
		if !ok {
			d = dirIdents{Mtime: mtime, Files: map[string]ident{}}
			c.Dirs[r.dir] = d
		}
		d.Files[r.name] = ident{ID: f.ID, Links: f.Links}
	}
	if w.lookups == 0 && len(c.Dirs) == len(w.old.Dirs) {
		return nil
	}
	return saveCache(w.cachePath, c)
}
