package op

import (
	stdpath "path"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/cache"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	log "github.com/sirupsen/logrus"
)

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
}

func NewCacheManager() *CacheManager {
	policy := cache.DefaultTTLPolicy()
	var linkSem chan struct{}
	if policy.MaxConcurrency > 0 {
		linkSem = make(chan struct{}, policy.MaxConcurrency)
	}
	return &CacheManager{
		ttlPolicy: policy,
		dirCache: cache.NewSWRCache[*directoryCache](cache.SWROptions{
			TTL:            policy.ListTTL,
			StaleTTL:       policy.ListStaleTTL,
			MaxConcurrency: policy.MaxConcurrency,
			RefreshTimeout: policy.RefreshTimeout,
			OnRefreshError: func(key string, err error) {
				log.Debugf("dir cache background refresh failed for %s: %v", key, err)
			},
		}),
		objMetaCache: cache.NewSWRCache[model.Obj](cache.SWROptions{
			TTL:            policy.MetaTTL,
			StaleTTL:       policy.MetaStaleTTL,
			MaxConcurrency: policy.MaxConcurrency,
			RefreshTimeout: policy.RefreshTimeout,
			OnRefreshError: func(key string, err error) {
				log.Debugf("meta cache background refresh failed for %s: %v", key, err)
			},
		}),
		linkCache: cache.NewTypedCache[*objWithLink](policy.LinkTTL),
		deleteCache: cache.NewSWRCache[struct{}](cache.SWROptions{
			TTL:      policy.DeleteTTL,
			StaleTTL: 0,
		}),
		linkSem:      linkSem,
		userCache:    cache.NewKeyedCache[*model.User](time.Hour),
		settingCache: cache.NewKeyedCache[any](time.Hour),
		detailCache:  cache.NewKeyedCache[*model.StorageDetails](time.Minute * 30),
	}
}

// global instance
var Cache = NewCacheManager()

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
	if storage.Config().NoCache {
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
		for _, obj := range dirCache.objs {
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

// cache user data
func (cm *CacheManager) SetUser(username string, user *model.User) {
	cm.userCache.Set(username, user)
}

// cached user data
func (cm *CacheManager) GetUser(username string) (*model.User, bool) {
	return cm.userCache.Get(username)
}

// remove user data from cache
func (cm *CacheManager) DeleteUser(username string) {
	cm.userCache.Delete(username)
}

// caches setting
func (cm *CacheManager) SetSetting(key string, setting *model.SettingItem) {
	cm.settingCache.Set(key, setting)
}

// cached setting
func (cm *CacheManager) GetSetting(key string) (*model.SettingItem, bool) {
	if data, exists := cm.settingCache.Get(key); exists {
		if setting, ok := data.(*model.SettingItem); ok {
			return setting, true
		}
	}
	return nil, false
}

// cache setting groups
func (cm *CacheManager) SetSettingGroup(key string, settings []model.SettingItem) {
	cm.settingCache.Set(key, settings)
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
}

type directoryCache struct {
	objs   []model.Obj
	sorted []model.Obj
	mu     sync.RWMutex

	dirtyFlags uint8
}

const (
	dirtyRemove uint8 = 1 << iota // 对象删除：刷新 sorted 副本，但不需要 full sort/extract
	dirtyUpdate                   // 对象更新：需要执行 full sort + extract
)

func newDirectoryCache(objs []model.Obj) *directoryCache {
	sorted := make([]model.Obj, len(objs))
	copy(sorted, objs)
	return &directoryCache{
		objs:   objs,
		sorted: sorted,
	}
}

func (dc *directoryCache) RemoveObject(name string) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	for i, obj := range dc.objs {
		if obj.GetName() == name {
			dc.objs = append(dc.objs[:i], dc.objs[i+1:]...)
			dc.dirtyFlags |= dirtyRemove
			break
		}
	}
}

func (dc *directoryCache) UpdateObject(oldName string, newObj model.Obj) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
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

func (dc *directoryCache) GetSortedObjects(meta driver.Meta) []model.Obj {
	dc.mu.RLock()
	if dc.dirtyFlags == 0 {
		dc.mu.RUnlock()
		return dc.sorted
	}
	dc.mu.RUnlock()
	dc.mu.Lock()
	defer dc.mu.Unlock()

	sorted := make([]model.Obj, len(dc.objs))
	copy(sorted, dc.objs)
	dc.sorted = sorted
	if dc.dirtyFlags&dirtyUpdate != 0 {
		storage := meta.GetStorage()
		if meta.Config().LocalSort {
			model.SortFiles(sorted, storage.OrderBy, storage.OrderDirection)
		}
		model.ExtractFolder(sorted, storage.ExtractFolder)
	}
	dc.dirtyFlags = 0
	return sorted
}
