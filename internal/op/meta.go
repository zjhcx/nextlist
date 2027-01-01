package op

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/OpenListTeam/OpenList/v4/internal/cache"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/singleflight"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"gorm.io/gorm"
)

type metaIndex struct {
	dbPtr             *gorm.DB
	exact             map[string]*model.Meta
	folded            map[string]*model.Meta // nil values mark ambiguous folded paths
	hasReadRestricted bool
}

var metaCache = func() *cache.MemCache[*model.Meta] {
	p := conf.ActiveRuntimeProfile()
	c := cache.NewMemCache(
		cache.WithShards[*model.Meta](p.CacheShards),
		cache.WithMaxEntries[*model.Meta](max(64, p.ObjMetaCacheEntries)),
	)
	cache.RegisterRebalance(func(rp conf.RuntimeProfile) {
		c.SetMaxEntries(max(64, rp.ObjMetaCacheEntries))
	})
	return c
}()

var (
	metaSnapshotMu  sync.RWMutex
	activeMetaIndex atomic.Pointer[metaIndex]
	metaG           singleflight.Group[*model.Meta]
	metaBatchG      singleflight.Group[struct{}]
)

// HasReadRestrictedMetas reports whether any configured Meta currently restricts
// read access to a specific user list, allowing directory listings to skip
// per-subdirectory meta walks when no read-restricted metas exist.
func HasReadRestrictedMetas() bool {
	curDB := db.GetDb()
	if curDB == nil {
		return false
	}
	if idx := activeMetaIndex.Load(); idx != nil && idx.dbPtr == curDB {
		return idx.hasReadRestricted
	}
	idx, err := getMetaIndex()
	if err != nil || idx == nil {
		return true
	}
	return idx.hasReadRestricted
}

func GetNearestMeta(path string) (*model.Meta, error) {
	path = utils.FixAndCleanPath(path)
	idx, err := getMetaIndex()
	if err != nil {
		return nil, err
	}
	if len(idx.exact) == 0 && len(idx.folded) == 0 {
		return nil, errs.MetaNotFound
	}
	for {
		if matched, ok := idx.exact[path]; ok {
			return matched, nil
		}
		if matched, ok := idx.folded[foldMetaPath(path)]; ok {
			if matched == nil {
				return nil, fmt.Errorf("multiple metas match %q case-insensitively", path)
			}
			return matched, nil
		}
		if path == "/" {
			return nil, errs.MetaNotFound
		}
		slash := strings.LastIndexByte(path, '/')
		if slash <= 0 {
			path = "/"
		} else {
			path = path[:slash]
		}
	}
}

// Use the same equivalence classes as strings.EqualFold, including e.g. ſ/S
// and the two lowercase sigmas. SimpleFold wraps to the smallest rune in its
// cycle. Prefer lowercase ASCII so common paths need no allocation.
func foldMetaPath(path string) string {
	needsFold := false
	for i := 0; i < len(path); i++ {
		c := path[i]
		if c >= 0x80 || ('A' <= c && c <= 'Z') {
			needsFold = true
			break
		}
	}
	if !needsFold {
		return path
	}
	return strings.Map(func(r rune) rune {
		if r > unicode.MaxASCII {
			next := unicode.SimpleFold(r)
			for next > r {
				next = unicode.SimpleFold(next)
			}
			r = next
		}
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, path)
}

func getMetaIndex() (*metaIndex, error) {
	curDB := db.GetDb()
	if idx := activeMetaIndex.Load(); idx != nil && idx.dbPtr == curDB {
		return idx, nil
	}
	metaSnapshotMu.Lock()
	defer metaSnapshotMu.Unlock()
	if idx := activeMetaIndex.Load(); idx != nil && idx.dbPtr == curDB {
		return idx, nil
	}
	metas, err := db.GetAllMetas()
	if err != nil {
		return nil, err
	}
	var exact, folded map[string]*model.Meta
	hasReadRestricted := false
	if len(metas) > 0 {
		exact = make(map[string]*model.Meta, len(metas))
		folded = make(map[string]*model.Meta, len(metas))
		for i := range metas {
			m := &metas[i]
			clean := utils.FixAndCleanPath(m.Path)
			exact[clean] = m
			key := foldMetaPath(clean)
			if _, exists := folded[key]; exists {
				folded[key] = nil
				hasReadRestricted = true
			} else {
				folded[key] = m
			}
			if len(m.ReadUsers) > 0 {
				hasReadRestricted = true
			}
		}
	}
	idx := &metaIndex{
		dbPtr:             curDB,
		exact:             exact,
		folded:            folded,
		hasReadRestricted: hasReadRestricted,
	}
	activeMetaIndex.Store(idx)
	return idx, nil
}

func GetMetaByPath(path string) (*model.Meta, error) {
	return getMetaByPath(utils.FixAndCleanPath(path))
}

func cacheMeta(path string, meta *model.Meta) {
	if meta == nil {
		ttl := Cache.GetTTLPolicy().MetaTTL
		if ttl <= 0 {
			ttl = time.Minute
		}
		metaCache.Set(path, nil, cache.WithEx[*model.Meta](ttl))
	} else {
		metaCache.Set(path, meta, cache.WithEx[*model.Meta](time.Hour))
	}
}

// PrefetchMetas warms the exact lookup cache only. All errors and unsupported
// dialects fall through to normal path-by-path resolution in listing order.
func PrefetchMetas(paths []string) {
	if len(paths) < 2 {
		return
	}
	switch db.GetDb().Dialector.Name() {
	case "sqlite", "postgres":
	default:
		return
	}
	var missing []string
	for _, path := range paths {
		path = utils.FixAndCleanPath(path)
		if _, ok := metaCache.Get(path); !ok {
			missing = append(missing, path)
		}
	}
	if len(missing) < 2 {
		return
	}
	// Concurrent listings with overlapping misses can share a prefetch. Any
	// remaining misses are handled by getMetaByPath.
	metaBatchG.Do(missing[0], func() (struct{}, error) {
		metaSnapshotMu.RLock()
		defer metaSnapshotMu.RUnlock()
		for batch := range slices.Chunk(missing, 256) {
			matches, err := db.GetMetasByPaths(batch)
			if err != nil {
				activeMetaIndex.Store(nil)
				return struct{}{}, err
			}
			for _, path := range batch {
				cacheMeta(path, matches[path])
			}
		}
		return struct{}{}, nil
	})
}

func getMetaByPath(path string) (*model.Meta, error) {
	if meta, ok := metaCache.Get(path); ok {
		if meta == nil {
			return nil, errs.MetaNotFound
		}
		return meta, nil
	}
	metaSnapshotMu.RLock()
	defer metaSnapshotMu.RUnlock()
	meta, err, _ := metaG.Do(path, func() (*model.Meta, error) {
		meta, err := db.GetMetaByPath(path)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				cacheMeta(path, nil)
				return nil, errs.MetaNotFound
			}
			activeMetaIndex.Store(nil)
			return nil, err
		}
		cacheMeta(path, meta)
		return meta, nil
	})
	return meta, err
}

// Invalidate after the write, including aliases accepted by the DB collation.
// The write lock excludes in-flight cache fills until invalidation is complete.
func invalidateMetas() {
	metaCache.Clear()
	activeMetaIndex.Store(nil)
	metaSnapshotMu.Unlock()
}

func DeleteMetaById(id uint) error {
	metaSnapshotMu.Lock()
	defer invalidateMetas()
	if _, err := db.GetMetaById(id); err != nil {
		return err
	}
	return db.DeleteMetaById(id)
}

func UpdateMeta(u *model.Meta) error {
	u.Path = utils.FixAndCleanPath(u.Path)
	metaSnapshotMu.Lock()
	defer invalidateMetas()
	if _, err := db.GetMetaById(u.ID); err != nil {
		return err
	}
	return db.UpdateMeta(u)
}

func CreateMeta(u *model.Meta) error {
	u.Path = utils.FixAndCleanPath(u.Path)
	metaSnapshotMu.Lock()
	defer invalidateMetas()
	return db.CreateMeta(u)
}

func GetMetaById(id uint) (*model.Meta, error) {
	return db.GetMetaById(id)
}

func GetMetas(pageIndex, pageSize int) (metas []model.Meta, count int64, err error) {
	return db.GetMetas(pageIndex, pageSize)
}
