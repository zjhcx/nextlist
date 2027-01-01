package op

import (
	stdpath "path"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/cache"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	log "github.com/sirupsen/logrus"
)

type fastSettingSnap struct {
	version       uint64
	expiresAtNano int64
	byKey         map[string]*model.SettingItem
}

type fastUserSnap struct {
	version       uint64
	expiresAtNano int64
	byName        map[string]*model.User
}

type CacheManager struct {
	mu           sync.RWMutex
	ttlPolicy    cache.TTLPolicy
	dirCache     *cache.SWRCache[*directoryCache]         // SWR cache for directory listings
	objMetaCache *cache.SWRCache[model.Obj]               // SWR cache for object metadata (driver.Getter)
	linkCache    *cache.TypedCache[*objWithLink]          // Cache for file download links
	deleteCache  *cache.SWRCache[struct{}]                // Tombstone cache for recently deleted paths
	linkSem      chan struct{}                            // Concurrency limit for external storage.Link calls
	userCache    *cache.KeyedCache[*model.User]           // Cache for user data
	settingCache *cache.KeyedCache[any]                   // Cache for settings
	detailCache  *cache.KeyedCache[*model.StorageDetails] // Cache for storage details

	snapMu      sync.Mutex
	settingSnap atomic.Pointer[fastSettingSnap]
	userSnap    atomic.Pointer[fastUserSnap]
}

func NewCacheManager() *CacheManager {
	profile := conf.ActiveRuntimeProfile()
	policy := cache.DefaultTTLPolicy()
	var linkSem chan struct{}
	if policy.MaxConcurrency > 0 {
		linkSem = make(chan struct{}, policy.MaxConcurrency)
	}
	cm := &CacheManager{
		ttlPolicy: policy,
		dirCache: cache.NewSWRCache[*directoryCache](cache.SWROptions{
			TTL:            policy.ListTTL,
			StaleTTL:       policy.ListStaleTTL,
			MaxConcurrency: policy.MaxConcurrency,
			RefreshTimeout: policy.RefreshTimeout,
			MaxEntries:     profile.DirCacheEntries,
			OnRefreshError: func(key string, err error) {
				log.Debugf("dir cache background refresh failed for %s: %v", key, err)
			},
		}),
		objMetaCache: cache.NewSWRCache[model.Obj](cache.SWROptions{
			TTL:            policy.MetaTTL,
			StaleTTL:       policy.MetaStaleTTL,
			MaxConcurrency: policy.MaxConcurrency,
			RefreshTimeout: policy.RefreshTimeout,
			MaxEntries:     profile.ObjMetaCacheEntries,
			OnRefreshError: func(key string, err error) {
				log.Debugf("meta cache background refresh failed for %s: %v", key, err)
			},
		}),
		linkCache: cache.NewTypedCache[*objWithLink](policy.LinkTTL),
		deleteCache: cache.NewSWRCache[struct{}](cache.SWROptions{
			TTL:        policy.DeleteTTL,
			StaleTTL:   0,
			MaxEntries: profile.DeleteCacheEntries,
		}),
		linkSem:      linkSem,
		userCache:    cache.NewKeyedCache[*model.User](time.Hour),
		settingCache: cache.NewKeyedCache[any](time.Hour),
		detailCache:  cache.NewKeyedCache[*model.StorageDetails](time.Minute * 30),
	}
	cm.ConfigureFromProfile(profile)
	return cm
}

// ConfigureFromProfile scales all in-memory cache entry caps dynamically from
// the supplied RuntimeProfile, trimming excess entries immediately when live
// free memory tightens.
func (cm *CacheManager) ConfigureFromProfile(p conf.RuntimeProfile) {
	cm.dirCache.SetMaxEntries(p.DirCacheEntries)
	cm.objMetaCache.SetMaxEntries(p.ObjMetaCacheEntries)
	cm.linkCache.SetMaxEntries(p.LinkCacheEntries)
	cm.deleteCache.SetMaxEntries(p.DeleteCacheEntries)
	cm.userCache.SetMaxEntries(p.UserCacheEntries)
	cm.settingCache.SetMaxEntries(p.SettingCacheEntries)
	cm.detailCache.SetMaxEntries(p.DetailCacheEntries)
}

// SettingCacheVersion returns the active settingCache mutation version counter.
func (cm *CacheManager) SettingCacheVersion() uint64 {
	return cm.settingCache.Version()
}

// global instance
var Cache = func() *CacheManager {
	cm := NewCacheManager()
	cache.RegisterRebalance(cm.ConfigureFromProfile)
	return cm
}()

// GetTTLPolicy returns a copy of the active cache TTL policy.
func (cm *CacheManager) GetTTLPolicy() cache.TTLPolicy {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.ttlPolicy
}

// SetTTLPolicy updates the TTL policy used for subsequent list, metadata,
// download link, and delete tombstone entries.
func (cm *CacheManager) SetTTLPolicy(policy cache.TTLPolicy) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.ttlPolicy = policy
}

// Stats returns snapshot counters for the SWR caches (list, meta, delete).
func (cm *CacheManager) Stats() map[string]cache.SWRCacheStats {
	return map[string]cache.SWRCacheStats{
		"list":   cm.dirCache.Stats(),
		"meta":   cm.objMetaCache.Stats(),
		"delete": cm.deleteCache.Stats(),
	}
}

func Key(storage driver.Driver, path string) string {
	return utils.GetFullPath(storage.GetStorage().MountPath, path)
}

// MarkDeleted records a delete tombstone and invalidates cached list/meta/link
// entries for the deleted path (and subtree for directories).
func (cm *CacheManager) MarkDeleted(storage driver.Driver, path string) {
	key := Key(storage, path)
	policy := cm.GetTTLPolicy()
	cm.deleteCache.SetWithTTL(key, struct{}{}, policy.DeleteTTL, 0)
	cm.objMetaCache.DeletePrefix(key)
	cm.linkCache.DeleteKey(key)
}

// IsDeleted reports whether path has an active delete tombstone.
func (cm *CacheManager) IsDeleted(storage driver.Driver, path string) bool {
	if storage.Config().NoCache || cm.deleteCache.IsEmpty() {
		return false
	}
	_, ok := cm.deleteCache.Get(Key(storage, path))
	return ok
}

// ClearDeleted removes any active delete tombstone for path.
func (cm *CacheManager) ClearDeleted(storage driver.Driver, path string) {
	cm.deleteCache.Delete(Key(storage, path))
}

// InvalidateMeta removes cached object metadata for path.
func (cm *CacheManager) InvalidateMeta(storage driver.Driver, path string) {
	cm.objMetaCache.Delete(Key(storage, path))
}

// ComputeObjETag returns a deterministic strong quoted ETag for an object,
// using its strongest available content hash or falling back to second-precision
// mtime and size.
func ComputeObjETag(obj model.Obj) string {
	if obj == nil {
		return ""
	}
	var buf [40]byte
	return string(appendObjETag(buf[:0], obj))
}

func appendObjETag(buf []byte, obj model.Obj) []byte {
	buf = append(buf, '"')
	var hash string
	for _, v := range obj.GetHash().Export() {
		if v > hash {
			hash = v
		}
	}
	if hash != "" {
		buf = append(buf, hash...)
	} else {
		buf = strconv.AppendInt(buf, obj.ModTime().Unix(), 16)
		buf = append(buf, '-')
		buf = strconv.AppendInt(buf, obj.GetSize(), 16)
	}
	return append(buf, '"')
}

// ComputeDirETag streams name, UTC timestamp and object ETag in listing order.
func ComputeDirETag(objs []model.Obj) string {
	h := cache.NewETagHash()
	buf := make([]byte, 0, 256)
	for _, obj := range objs {
		buf = append(buf[:0], obj.GetName()...)
		buf = obj.ModTime().UTC().AppendFormat(append(buf, 0), "20060102150405")
		buf = appendObjETag(append(buf, 0), obj)
		_, _ = h.Write(append(buf, 0))
	}
	return h.ETag()
}

// GetDirETag returns the cached ETag for a directory listing (fresh or stale).
func (cm *CacheManager) GetDirETag(storage driver.Driver, dirPath string) (string, bool) {
	if storage.Config().NoCache {
		return "", false
	}
	dc, state := cm.dirCache.GetState(Key(storage, dirPath))
	if state == cache.CacheMiss || dc == nil {
		return "", false
	}
	return dc.ETag(), true
}

// GetCachedObjectETag returns a cached ETag for a file from objMetaCache or
// its parent directory cache (fresh or stale) without querying upstream.
func (cm *CacheManager) GetCachedObjectETag(storage driver.Driver, path string) (string, bool) {
	if storage.Config().NoCache {
		return "", false
	}
	path = utils.FixAndCleanPath(path)
	if cm.IsDeleted(storage, path) {
		return "", false
	}
	if obj, state := cm.objMetaCache.GetState(Key(storage, path)); state != cache.CacheMiss && obj != nil {
		return ComputeObjETag(obj), true
	}
	dir, name := stdpath.Split(path)
	if dc, state := cm.dirCache.GetState(Key(storage, dir)); state != cache.CacheMiss && dc != nil {
		if f := dc.snapshot(storage).lookup(name); f != nil {
			return ComputeObjETag(f), true
		}
	}
	return "", false
}

// RecordMetaNotModified increments the 304 Not Modified counter for metadata/ETag hits.
func (cm *CacheManager) RecordMetaNotModified() {
	cm.objMetaCache.RecordNotModified()
}

// recursively delete directory and its children from dirCache, objMetaCache, and linkCache
func (cm *CacheManager) DeleteDirectoryTree(storage driver.Driver, dirPath string) {
	if storage.Config().NoCache {
		return
	}
	cm.deleteDirectoryTree(Key(storage, dirPath))
}

func (cm *CacheManager) deleteDirectoryTree(key string) {
	cm.objMetaCache.DeletePrefix(key)
	if dirCache, exists := cm.dirCache.Pop(key); exists {
		dirCache.mu.RLock()
		objs := slices.Clone(dirCache.objs)
		dirCache.mu.RUnlock()
		for _, obj := range objs {
			if obj.IsDir() {
				cm.deleteDirectoryTree(stdpath.Join(key, obj.GetName()))
			} else {
				cm.linkCache.DeleteKey(stdpath.Join(key, obj.GetName()))
			}
		}
	}
}

// remove directory from dirCache
func (cm *CacheManager) DeleteDirectory(storage driver.Driver, dirPath string) {
	if storage.Config().NoCache {
		return
	}
	key := Key(storage, dirPath)
	cm.dirCache.Delete(key)
	cm.objMetaCache.Delete(key)
}

// remove object from dirCache.
// if it's a directory, remove all its children from dirCache too.
// if it's a file, remove its link from linkCache.
func (cm *CacheManager) removeDirectoryObject(storage driver.Driver, dirPath string, obj model.Obj) {
	key := Key(storage, dirPath)
	objKey := stdpath.Join(key, obj.GetName())
	cm.objMetaCache.DeletePrefix(objKey)
	if !obj.IsDir() {
		cm.linkCache.DeleteKey(objKey)
	}

	if storage.Config().NoCache {
		return
	}
	if dirCache, exist := cm.dirCache.Get(key); exist {
		if obj.IsDir() {
			cm.deleteDirectoryTree(objKey)
		}
		dirCache.RemoveObject(obj.GetName())
	}
}

const (
	maxFastSettingSnapEntries = 256
	maxFastUserSnapEntries    = 64
	fastSnapTTL               = 55 * time.Minute
)

func (cm *CacheManager) promoteUserSnap(username string, user *model.User, expectedVer uint64) {
	cm.snapMu.Lock()
	defer cm.snapMu.Unlock()
	if cm.userCache.Version() != expectedVer {
		return
	}
	now := time.Now()
	prev := cm.userSnap.Load()
	if prev != nil && prev.version == expectedVer && now.UnixNano() < prev.expiresAtNano {
		if _, ok := prev.byName[username]; ok || len(prev.byName) >= maxFastUserSnapEntries {
			return
		}
		next := make(map[string]*model.User, len(prev.byName)+1)
		for k, v := range prev.byName {
			next[k] = v
		}
		next[username] = user
		cm.userSnap.Store(&fastUserSnap{
			version:       expectedVer,
			expiresAtNano: prev.expiresAtNano,
			byName:        next,
		})
		return
	}
	cm.userSnap.Store(&fastUserSnap{
		version:       expectedVer,
		expiresAtNano: now.Add(fastSnapTTL).UnixNano(),
		byName:        map[string]*model.User{username: user},
	})
}

// cache user data
func (cm *CacheManager) SetUser(username string, user *model.User) {
	cm.snapMu.Lock()
	prev := cm.userSnap.Load()
	prevVer := cm.userCache.Version()
	cm.userCache.Set(username, user)
	newVer := cm.userCache.Version()
	now := time.Now()
	if prev != nil && prev.version == prevVer && newVer == prevVer+1 &&
		now.UnixNano() < prev.expiresAtNano && len(prev.byName) < maxFastUserSnapEntries {
		next := make(map[string]*model.User, len(prev.byName)+1)
		for k, v := range prev.byName {
			next[k] = v
		}
		next[username] = user
		cm.userSnap.Store(&fastUserSnap{
			version:       newVer,
			expiresAtNano: prev.expiresAtNano,
			byName:        next,
		})
	} else {
		cm.userSnap.Store(&fastUserSnap{
			version:       newVer,
			expiresAtNano: now.Add(fastSnapTTL).UnixNano(),
			byName:        map[string]*model.User{username: user},
		})
	}
	cm.snapMu.Unlock()
}

// cached user data
func (cm *CacheManager) GetUser(username string) (*model.User, bool) {
	curVer := cm.userCache.Version()
	if snap := cm.userSnap.Load(); snap != nil && snap.version == curVer && time.Now().UnixNano() < snap.expiresAtNano {
		if u, ok := snap.byName[username]; ok {
			return u, true
		}
	}
	u, ok := cm.userCache.Get(username)
	if ok {
		cm.promoteUserSnap(username, u, cm.userCache.Version())
	}
	return u, ok
}

// remove user data from cache
func (cm *CacheManager) DeleteUser(username string) {
	cm.snapMu.Lock()
	cm.userCache.Delete(username)
	cm.userSnap.Store(nil)
	cm.snapMu.Unlock()
}

func (cm *CacheManager) promoteSettingSnap(key string, setting *model.SettingItem, expectedVer uint64) {
	cm.snapMu.Lock()
	defer cm.snapMu.Unlock()
	if cm.settingCache.Version() != expectedVer {
		return
	}
	now := time.Now()
	prev := cm.settingSnap.Load()
	if prev != nil && prev.version == expectedVer && now.UnixNano() < prev.expiresAtNano {
		if _, ok := prev.byKey[key]; ok || len(prev.byKey) >= maxFastSettingSnapEntries {
			return
		}
		next := make(map[string]*model.SettingItem, len(prev.byKey)+1)
		for k, v := range prev.byKey {
			next[k] = v
		}
		next[key] = setting
		cm.settingSnap.Store(&fastSettingSnap{
			version:       expectedVer,
			expiresAtNano: prev.expiresAtNano,
			byKey:         next,
		})
		return
	}
	cm.settingSnap.Store(&fastSettingSnap{
		version:       expectedVer,
		expiresAtNano: now.Add(fastSnapTTL).UnixNano(),
		byKey:         map[string]*model.SettingItem{key: setting},
	})
}

// caches setting
func (cm *CacheManager) SetSetting(key string, setting *model.SettingItem) {
	cm.snapMu.Lock()
	prev := cm.settingSnap.Load()
	prevVer := cm.settingCache.Version()
	cm.settingCache.Set(key, setting)
	newVer := cm.settingCache.Version()
	now := time.Now()
	if prev != nil && prev.version == prevVer && newVer == prevVer+1 &&
		now.UnixNano() < prev.expiresAtNano && len(prev.byKey) < maxFastSettingSnapEntries {
		next := make(map[string]*model.SettingItem, len(prev.byKey)+1)
		for k, v := range prev.byKey {
			next[k] = v
		}
		next[key] = setting
		cm.settingSnap.Store(&fastSettingSnap{
			version:       newVer,
			expiresAtNano: prev.expiresAtNano,
			byKey:         next,
		})
	} else {
		cm.settingSnap.Store(&fastSettingSnap{
			version:       newVer,
			expiresAtNano: now.Add(fastSnapTTL).UnixNano(),
			byKey:         map[string]*model.SettingItem{key: setting},
		})
	}
	cm.snapMu.Unlock()
}

// cached setting
func (cm *CacheManager) GetSetting(key string) (*model.SettingItem, bool) {
	curVer := cm.settingCache.Version()
	if snap := cm.settingSnap.Load(); snap != nil && snap.version == curVer && time.Now().UnixNano() < snap.expiresAtNano {
		if setting, ok := snap.byKey[key]; ok {
			return setting, true
		}
	}
	if data, exists := cm.settingCache.Get(key); exists {
		if setting, ok := data.(*model.SettingItem); ok {
			cm.promoteSettingSnap(key, setting, cm.settingCache.Version())
			return setting, true
		}
	}
	return nil, false
}

// cache setting groups
func (cm *CacheManager) SetSettingGroup(key string, settings []model.SettingItem) {
	cm.snapMu.Lock()
	prev := cm.settingSnap.Load()
	prevVer := cm.settingCache.Version()
	cm.settingCache.Set(key, settings)
	newVer := cm.settingCache.Version()
	if prev != nil && prev.version == prevVer && newVer == prevVer+1 && time.Now().UnixNano() < prev.expiresAtNano {
		cm.settingSnap.Store(&fastSettingSnap{
			version:       newVer,
			expiresAtNano: prev.expiresAtNano,
			byKey:         prev.byKey,
		})
	}
	cm.snapMu.Unlock()
}

// cached setting group
func (cm *CacheManager) GetSettingGroup(key string) ([]model.SettingItem, bool) {
	if data, exists := cm.settingCache.Get(key); exists {
		if settings, ok := data.([]model.SettingItem); ok {
			return settings, true
		}
	}
	return nil, false
}

func (cm *CacheManager) SetStorageDetails(storage driver.Driver, details *model.StorageDetails) {
	if storage.Config().NoCache {
		return
	}
	expiration := time.Minute * time.Duration(storage.GetStorage().CacheExpiration)
	cm.detailCache.SetWithTTL(utils.FixAndCleanPath(storage.GetStorage().MountPath), details, expiration)
}

func (cm *CacheManager) GetStorageDetails(storage driver.Driver) (*model.StorageDetails, bool) {
	return cm.detailCache.Get(utils.FixAndCleanPath(storage.GetStorage().MountPath))
}

func (cm *CacheManager) InvalidateStorageDetails(storage driver.Driver) {
	cm.detailCache.Delete(utils.FixAndCleanPath(storage.GetStorage().MountPath))
}

// clears all caches
func (cm *CacheManager) ClearAll() {
	cm.dirCache.Clear()
	cm.objMetaCache.Clear()
	cm.linkCache.Clear()
	cm.deleteCache.Clear()
	cm.userCache.Clear()
	cm.settingCache.Clear()
	cm.detailCache.Clear()
	cm.settingSnap.Store(nil)
	cm.userSnap.Store(nil)
	adminUser.Store(nil)
	guestUser.Store(nil)
}

type directoryCache struct {
	// Keep only the immutable snapshot until the first write. Once allocated,
	// objs preserves driver order independently of sorting the next snapshot.
	objs   []model.Obj
	sorted *directorySnapshot
	etag   string
	mu     sync.RWMutex

	dirtyFlags uint8
}

const (
	dirtyRemove uint8 = 1 << iota // 对象删除：刷新 sorted 副本，但不需要 full sort/extract
	dirtyUpdate                   // 对象更新：需要执行 full sort + extract
)

func newDirectoryCache(objs []model.Obj) *directoryCache {
	return &directoryCache{sorted: newDirectorySnapshot(objs)}
}

// Caller holds dc.mu. Published snapshots must never be modified in place.
func (dc *directoryCache) objects() []model.Obj {
	if dc.objs == nil {
		return dc.sorted.objs
	}
	return dc.objs
}

func (dc *directoryCache) prepareWrite() {
	if dc.objs == nil {
		dc.objs = make([]model.Obj, len(dc.sorted.objs), len(dc.sorted.objs)+1)
		copy(dc.objs, dc.sorted.objs)
	}
	dc.etag = ""
}

// ETag returns the cached ETag for this directory snapshot.
func (dc *directoryCache) ETag() string {
	dc.mu.RLock()
	etag := dc.etag
	dc.mu.RUnlock()
	if etag != "" {
		return etag
	}
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if dc.etag == "" {
		dc.etag = ComputeDirETag(dc.objects())
	}
	return dc.etag
}

func (dc *directoryCache) RemoveObject(name string) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	for i, obj := range dc.objects() {
		if obj.GetName() == name {
			dc.prepareWrite()
			dc.objs = slices.Delete(dc.objs, i, i+1)
			dc.dirtyFlags |= dirtyRemove
			break
		}
	}
}

func (dc *directoryCache) UpdateObject(oldName string, newObj model.Obj) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	dc.prepareWrite()
	if oldName != "" {
		for i, obj := range dc.objs {
			if obj.GetName() == oldName {
				dc.objs[i] = newObj
				dc.dirtyFlags |= dirtyUpdate
				return
			}
		}
	}
	dc.objs = append(dc.objs, newObj)
	dc.dirtyFlags |= dirtyUpdate
}

// Published snapshots are immutable. Lookups can build a private index without
// blocking writers or retaining any entries from the next directory version.
type directorySnapshot struct {
	objs      []model.Obj
	lookups   atomic.Uint32
	once      sync.Once
	byName    map[string]int
	dedupOnce sync.Once
	deduped   []model.Obj
	hasDirs   bool
}

func newDirectorySnapshot(objs []model.Obj) *directorySnapshot {
	s := &directorySnapshot{objs: make([]model.Obj, len(objs))}
	copy(s.objs, objs)
	return s
}

// DeduplicateObjs returns objs with duplicate names removed (preserving first
// occurrence order, matching model.ObjMerge) and reports whether any entry in
// the deduplicated result is a directory. When reuseIfUnique is true and all
// names are already unique, objs is returned without allocating a new slice.
func DeduplicateObjs(objs []model.Obj, reuseIfUnique bool) ([]model.Obj, bool) {
	n := len(objs)
	if n == 0 {
		return nil, false
	}
	if n <= 16 {
		hasDirs := false
		hasDup := false
		for i, obj := range objs {
			name := obj.GetName()
			dup := false
			for j := 0; j < i; j++ {
				if objs[j].GetName() == name {
					dup = true
					break
				}
			}
			if dup {
				hasDup = true
				continue
			}
			if obj.IsDir() {
				hasDirs = true
			}
		}
		if !hasDup {
			if reuseIfUnique {
				return objs, hasDirs
			}
			return slices.Clone(objs), hasDirs
		}
		out := make([]model.Obj, 0, n-1)
		for i, obj := range objs {
			name := obj.GetName()
			dup := false
			for j := 0; j < i; j++ {
				if objs[j].GetName() == name {
					dup = true
					break
				}
			}
			if !dup {
				out = append(out, obj)
			}
		}
		return out, hasDirs
	}

	seen := make(map[string]struct{}, n)
	hasDirs := false
	var out []model.Obj
	for i, obj := range objs {
		name := obj.GetName()
		before := len(seen)
		seen[name] = struct{}{}
		if len(seen) == before {
			if out == nil {
				out = make([]model.Obj, i, n-1)
				copy(out, objs[:i])
			}
			continue
		}
		if obj.IsDir() {
			hasDirs = true
		}
		if out != nil {
			out = append(out, obj)
		}
	}
	if out != nil {
		return out, hasDirs
	}
	if reuseIfUnique {
		return objs, hasDirs
	}
	return slices.Clone(objs), hasDirs
}

func (s *directorySnapshot) deduplicated() ([]model.Obj, bool) {
	s.dedupOnce.Do(func() {
		s.deduped, s.hasDirs = DeduplicateObjs(s.objs, true)
	})
	return s.deduped, s.hasDirs
}

func (s *directorySnapshot) lookup(name string) model.Obj {
	// Amortize the map only for large directories with repeated point reads.
	if len(s.objs) >= 256 && (s.lookups.Load() >= 8 || s.lookups.Add(1) >= 8) {
		s.once.Do(func() {
			s.byName = make(map[string]int, len(s.objs))
			// Reverse insertion preserves the first match for duplicate names.
			for i := len(s.objs) - 1; i >= 0; i-- {
				s.byName[s.objs[i].GetName()] = i
			}
		})
		if i, ok := s.byName[name]; ok {
			return s.objs[i]
		}
		return nil
	}
	for _, obj := range s.objs {
		if obj.GetName() == name {
			return obj
		}
	}
	return nil
}

func (dc *directoryCache) GetSortedObjects(meta driver.Meta) []model.Obj {
	return dc.snapshot(meta).objs
}

func (dc *directoryCache) GetDeduplicatedObjects(meta driver.Meta) ([]model.Obj, bool) {
	return dc.snapshot(meta).deduplicated()
}

func (dc *directoryCache) snapshot(meta driver.Meta) *directorySnapshot {
	dc.mu.RLock()
	if dc.dirtyFlags == 0 {
		s := dc.sorted
		dc.mu.RUnlock()
		return s
	}
	dc.mu.RUnlock()
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if dc.dirtyFlags == 0 {
		return dc.sorted
	}

	s := newDirectorySnapshot(dc.objs)
	if dc.dirtyFlags&dirtyUpdate != 0 {
		storage := meta.GetStorage()
		if meta.Config().LocalSort {
			model.SortFiles(s.objs, storage.OrderBy, storage.OrderDirection)
		}
		model.ExtractFolder(s.objs, storage.ExtractFolder)
	}
	dc.sorted = s
	dc.dirtyFlags = 0
	return s
}
