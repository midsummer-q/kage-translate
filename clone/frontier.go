package clone

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// frontier is the deduped set of page URLs kage has already seen. It is small,
// concurrency-safe, and persists completed and pending work so --resume can
// continue after an interruption. The actual queueing is handled by the
// cloner's channels.
type frontier struct {
	mu      sync.Mutex
	seen    map[string]bool // queued or visited
	visited map[string]bool // fully written
	pending map[string]pendingPage
}

func newFrontier() *frontier {
	return &frontier{
		seen:    map[string]bool{},
		visited: map[string]bool{},
		pending: map[string]pendingPage{},
	}
}

type pendingPage struct {
	URL   string `json:"url"`
	Depth int    `json:"depth"`
}

// offer reports whether key is new (and records it as seen). A repeated key
// returns false so it is enqueued only once.
func (f *frontier) offer(key string, page pendingPage) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.seen[key] {
		return false
	}
	f.seen[key] = true
	f.pending[key] = page
	return true
}

// markVisited records that a page was written.
func (f *frontier) markVisited(key string) {
	f.mu.Lock()
	f.visited[key] = true
	delete(f.pending, key)
	f.mu.Unlock()
}

// isVisited reports whether a page was already written in a previous run.
func (f *frontier) isVisited(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.visited[key]
}

func (f *frontier) visitedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.visited)
}

// state is the JSON shape persisted for resume.
type state struct {
	Visited []string      `json:"visited"`
	Pending []pendingPage `json:"pending,omitempty"`
}

// load restores the visited set and returns pending pages for requeueing; a
// missing file is not an error.
func (f *frontier) load(path string) ([]pendingPage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var s state
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	f.mu.Lock()
	for _, v := range s.Visited {
		f.visited[v] = true
		f.seen[v] = true
	}
	f.mu.Unlock()
	return s.Pending, nil
}

// save writes the visited and pending sets atomically (write temp, rename).
func (f *frontier) save(path string) error {
	f.mu.Lock()
	visited := make([]string, 0, len(f.visited))
	for v := range f.visited {
		visited = append(visited, v)
	}
	pending := make([]pendingPage, 0, len(f.pending))
	for _, page := range f.pending {
		pending = append(pending, page)
	}
	f.mu.Unlock()
	sort.Strings(visited)
	sort.Slice(pending, func(i, j int) bool {
		if pending[i].URL == pending[j].URL {
			return pending[i].Depth < pending[j].Depth
		}
		return pending[i].URL < pending[j].URL
	})

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(state{Visited: visited, Pending: pending}, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
