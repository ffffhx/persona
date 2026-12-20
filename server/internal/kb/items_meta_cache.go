package kb

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// itemMetaCache bounds decoded item metadata kept by a Store (#35701).
//
// Defaults are deliberately generous enough for a large archive (65,536 entries, 128 MiB of estimated metadata) while
// still bounded, and can be tuned with KB_ITEM_META_CACHE_ENTRIES / KB_ITEM_META_CACHE_BYTES or
// Store.SetItemMetaCacheLimits before concurrent use. Insertion is FIFO per shard so a full scan whose working set
// fits the limits evicts nothing.
const (
	itemMetaCacheShards         = 16
	defaultItemMetaCacheEntries = 65536
	defaultItemMetaCacheBytes   = int64(128 << 20)
	itemMetaCacheEstimateFixed  = int64(512)
	itemMetaCacheEnvEntries     = "KB_ITEM_META_CACHE_ENTRIES"
	itemMetaCacheEnvBytes       = "KB_ITEM_META_CACHE_BYTES"
)

type itemMetaEntry struct {
	stamp metaStamp
	item  Item // immutable after publication; readers clone it
	size  int64
	elem  *list.Element
}

type itemMetaShard struct {
	mu      sync.RWMutex
	entries map[string]*itemMetaEntry
	order   *list.List // paths, newest first; the back is the oldest insertion
	bytes   int64
}

type itemMetaCache struct {
	shards     [itemMetaCacheShards]itemMetaShard
	reads      atomic.Int64 // file reads that missed the cache (tests)
	maxEntries atomic.Int64 // 0: default
	maxBytes   atomic.Int64 // 0: default
}

func itemMetaEnvLimit(name string, fallback int64) int64 {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func (c *itemMetaCache) configureFromEnv() {
	c.maxEntries.Store(itemMetaEnvLimit(itemMetaCacheEnvEntries, defaultItemMetaCacheEntries))
	c.maxBytes.Store(itemMetaEnvLimit(itemMetaCacheEnvBytes, defaultItemMetaCacheBytes))
}

// SetItemMetaCacheLimits changes the cache bounds for this Store. Non-positive values restore the defaults.
func (s *Store) SetItemMetaCacheLimits(entries int, maxBytes int64) {
	if entries <= 0 {
		entries = defaultItemMetaCacheEntries
	}
	if maxBytes <= 0 {
		maxBytes = defaultItemMetaCacheBytes
	}
	s.itemMeta.maxEntries.Store(int64(entries))
	s.itemMeta.maxBytes.Store(maxBytes)
}

func (c *itemMetaCache) limits() (int, int64) {
	entries := c.maxEntries.Load()
	if entries <= 0 {
		entries = defaultItemMetaCacheEntries
	}
	maxBytes := c.maxBytes.Load()
	if maxBytes <= 0 {
		maxBytes = defaultItemMetaCacheBytes
	}
	perEntries := max(1, int((entries+itemMetaCacheShards-1)/itemMetaCacheShards))
	perBytes := max(int64(1), maxBytes/itemMetaCacheShards)
	return perEntries, perBytes
}

func (c *itemMetaCache) shard(path string) *itemMetaShard {
	h := uint32(2166136261)
	for i := 0; i < len(path); i++ {
		h ^= uint32(path[i])
		h *= 16777619
	}
	return &c.shards[h&(itemMetaCacheShards-1)]
}

func cloneItemMetadata(it Item) Item {
	it.Projects = slices.Clone(it.Projects)
	it.Signals = slices.Clone(it.Signals)
	it.Tags = slices.Clone(it.Tags)
	it.LockedFields = slices.Clone(it.LockedFields)
	if len(it.Provenance) > 0 {
		pr := make(map[string]Provenance, len(it.Provenance))
		for k, v := range it.Provenance {
			v.Evidence = slices.Clone(v.Evidence)
			pr[k] = v
		}
		it.Provenance = pr
	} else {
		it.Provenance = nil
	}
	if len(it.Excluded) > 0 {
		ex := make(map[string][]string, len(it.Excluded))
		for k, v := range it.Excluded {
			ex[k] = slices.Clone(v)
		}
		it.Excluded = ex
	} else {
		it.Excluded = nil
	}
	return it
}

func estimateItemMetaBytes(path string, it Item) int64 {
	n := itemMetaCacheEstimateFixed + int64(len(path))
	n += int64(len(it.Kind) + len(it.Source) + len(it.ID) + len(it.Title) + len(it.URL) + len(it.Where) + len(it.Note))
	n += int64(len(it.Importance) + len(it.Pinned))
	for _, s := range it.Projects {
		n += int64(len(s)) + 16
	}
	for _, s := range it.Signals {
		n += int64(len(s)) + 16
	}
	for _, s := range it.Tags {
		n += int64(len(s)) + 16
	}
	for _, s := range it.LockedFields {
		n += int64(len(s)) + 16
	}
	for k, v := range it.Provenance {
		n += int64(len(k)+len(v.By)) + 32
		for _, ev := range v.Evidence {
			n += int64(len(ev.Chat)+len(ev.Day)) + 24
		}
	}
	for k, vs := range it.Excluded {
		n += int64(len(k)) + 32
		for _, v := range vs {
			n += int64(len(v)) + 16
		}
	}
	return n
}

func (c *itemMetaCache) get(path string, st metaStamp) (Item, bool) {
	sh := c.shard(path)
	sh.mu.RLock()
	e := sh.entries[path]
	if e == nil || e.stamp != st {
		sh.mu.RUnlock()
		return Item{}, false
	}
	it := cloneItemMetadata(e.item)
	sh.mu.RUnlock()
	return it, true
}

func (c *itemMetaCache) removeLocked(sh *itemMetaShard, path string, e *itemMetaEntry) {
	delete(sh.entries, path)
	if e.elem != nil && sh.order != nil {
		sh.order.Remove(e.elem)
		e.elem = nil
	}
	sh.bytes -= e.size
	if sh.bytes < 0 {
		sh.bytes = 0
	}
}

func (c *itemMetaCache) put(path string, st metaStamp, it *Item) {
	stored := cloneItemMetadata(*it)
	size := estimateItemMetaBytes(path, stored)
	maxEntries, maxBytes := c.limits()
	sh := c.shard(path)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.entries == nil {
		sh.entries = map[string]*itemMetaEntry{}
		sh.order = list.New()
	}
	if prev := sh.entries[path]; prev != nil {
		c.removeLocked(sh, path, prev)
	}
	if size > maxBytes {
		return
	}
	for len(sh.entries) >= maxEntries || sh.bytes+size > maxBytes {
		back := sh.order.Back()
		if back == nil {
			break
		}
		oldPath := back.Value.(string)
		if old := sh.entries[oldPath]; old != nil {
			c.removeLocked(sh, oldPath, old)
		} else {
			sh.order.Remove(back)
		}
	}
	e := &itemMetaEntry{stamp: st, item: stored, size: size, elem: sh.order.PushFront(path)}
	sh.entries[path] = e
	sh.bytes += size
}

func (c *itemMetaCache) drop(path string) {
	sh := c.shard(path)
	sh.mu.Lock()
	if prev := sh.entries[path]; prev != nil {
		c.removeLocked(sh, path, prev)
	}
	sh.mu.Unlock()
}

func isItemKind(kind string) bool {
	return kind == KindDoc || kind == KindMeeting || kind == KindEvent
}

// IsCanceled reports whether err is a context cancellation or deadline exceeded error.
func IsCanceled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// Tagged returns entries carrying tag (or all entries unchanged when tag is empty).
func Tagged(entries []Entry, tag string) []Entry {
	if tag == "" {
		return entries
	}
	out := make([]Entry, 0, len(entries))
	for _, en := range entries {
		if slices.Contains(en.Tags, tag) {
			out = append(out, en)
		}
	}
	return out
}

func (s *Store) entityIDs(kind string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.Dir, kind))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			out = append(out, name)
		} else if id, ok := strings.CutSuffix(name, ".json"); ok {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (s *Store) itemMetadata(ctx context.Context, kind, id string) (*Item, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	path := s.entityPath(kind, id)
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.itemMeta.drop(path)
			return nil, false, nil
		}
		return nil, false, nil
	}
	st := fileMetaStamp(info)
	if cached, ok := s.itemMeta.get(path, st); ok {
		return &cached, true, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	s.itemMeta.reads.Add(1)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.itemMeta.drop(path)
		}
		return nil, false, nil
	}
	var it Item
	if err := json.Unmarshal(raw, &it); err != nil {
		return nil, false, nil
	}
	it.persisted = true
	if after, err := os.Stat(path); err == nil && fileMetaStamp(after) == st {
		s.itemMeta.put(path, st, &it)
	}
	return &it, true, nil
}

// Items lists the items of kind using the bounded metadata cache.
func (s *Store) Items(kind string) []*Item {
	out, _ := s.ItemsContext(context.Background(), kind)
	return out
}

// ItemsContext lists the items of kind with cancellation between files.
func (s *Store) ItemsContext(ctx context.Context, kind string) ([]*Item, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ids, _ := s.entityIDs(kind)
	var out []*Item
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		it, ok, err := s.itemMetadata(ctx, kind, id)
		if err != nil {
			return out, err
		}
		if ok {
			out = append(out, it)
		}
	}
	return out, nil
}

func (s *Store) Chats() []*Chat {
	out, _ := s.ChatsContext(context.Background())
	return out
}

// ChatsContext lists chats with cancellation between metadata files.
func (s *Store) ChatsContext(ctx context.Context) ([]*Chat, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ids, _ := s.entityIDs(KindChat)
	var out []*Chat
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if c, ok := s.Chat(id); ok {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *Store) People() []*Person {
	out, _ := s.PeopleContext(context.Background())
	return out
}

// PeopleContext lists people with cancellation between metadata files.
func (s *Store) PeopleContext(ctx context.Context) ([]*Person, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ids, _ := s.entityIDs(KindPerson)
	var out []*Person
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if p, ok := s.Person(id); ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *Store) Projects() []*Project {
	out, _ := s.ProjectsContext(context.Background())
	return out
}

// ProjectsContext lists projects with cancellation between metadata files.
func (s *Store) ProjectsContext(ctx context.Context) ([]*Project, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ids, _ := s.entityIDs(KindProject)
	var out []*Project
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if p, ok := s.Project(id); ok {
			out = append(out, p)
		}
	}
	return out, nil
}
