// Package disk measures how much disk each worktree of a project takes,
// counting hardlinked files once and telling bytes a worktree owns alone from
// bytes it shares with other places.
package disk

// Category is the bucket a file's bytes are reported under.
type Category uint8

const (
	Rest Category = iota
	NodeModules
	BuildCache
	Git
)

var buildCacheDirs = map[string]bool{
	".next": true, "dist": true, "build": true, "target": true, ".turbo": true, ".cache": true,
}

// childCategory decides the category of a directory's contents from its name.
// The first matching ancestor wins, so dist inside node_modules stays
// node_modules, and only the worktree's own top-level .git counts as git.
func childCategory(parent Category, atRoot bool, name string) Category {
	if parent != Rest {
		return parent
	}
	switch {
	case atRoot && name == ".git":
		return Git
	case name == "node_modules":
		return NodeModules
	case buildCacheDirs[name]:
		return BuildCache
	}
	return Rest
}

// FileID identifies a file across all its hardlinks.
type FileID struct {
	Volume uint64
	Index  uint64
}

// File is one directory entry seen during a scan.
type File struct {
	Worktree int
	Size     int64
	Cat      Category
	ID       FileID
	// Links is the file's hardlink count; 0 means its identity is unknown, and
	// it is then treated as a file with a single link.
	Links uint32
}

type Usage struct {
	Total       int64 `json:"total_bytes"`
	Unique      int64 `json:"unique_bytes"`
	Shared      int64 `json:"shared_bytes"`
	NodeModules int64 `json:"node_modules_bytes"`
	BuildCaches int64 `json:"build_cache_bytes"`
	Git         int64 `json:"git_bytes"`
	Rest        int64 `json:"rest_bytes"`
}

func (u *Usage) add(c Category, size int64, unique bool) {
	u.Total += size
	if unique {
		u.Unique += size
	} else {
		u.Shared += size
	}
	switch c {
	case NodeModules:
		u.NodeModules += size
	case BuildCache:
		u.BuildCaches += size
	case Git:
		u.Git += size
	default:
		u.Rest += size
	}
}

type sighting struct {
	count int
	cat   Category
}

type linked struct {
	size  int64
	links uint32
	in    map[int]sighting
}

// Account totals files per worktree and for the project. A file is counted
// once per worktree and once in the project total however many links point
// at it. It is unique to a worktree only when that worktree holds every one
// of its links, because only then does deleting the worktree free it.
func Account(worktrees int, files []File) ([]Usage, int64) {
	return account(worktrees, files)
}

func account(worktrees int, lists ...[]File) ([]Usage, int64) {
	per := make([]Usage, worktrees)
	var project int64
	groups := map[FileID]*linked{}
	var order []FileID
	for _, files := range lists {
		for _, f := range files {
			if f.Links <= 1 {
				per[f.Worktree].add(f.Cat, f.Size, true)
				project += f.Size
				continue
			}
			g, ok := groups[f.ID]
			if !ok {
				g = &linked{size: f.Size, links: f.Links, in: map[int]sighting{}}
				groups[f.ID] = g
				order = append(order, f.ID)
			}
			s, ok := g.in[f.Worktree]
			if !ok {
				s = sighting{cat: f.Cat}
			}
			s.count++
			g.in[f.Worktree] = s
		}
	}
	for _, id := range order {
		g := groups[id]
		project += g.size
		for wt, s := range g.in {
			unique := len(g.in) == 1 && uint32(s.count) >= g.links
			per[wt].add(s.cat, g.size, unique)
		}
	}
	return per, project
}
