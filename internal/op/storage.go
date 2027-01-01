package op

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/generic_sync"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/pkg/errors"
	log "github.com/sirupsen/logrus"
)

type mountGroup struct {
	actualMount string
	drivers     []driver.Driver
	rr          *atomic.Uint64
}

type virtualChildTemplate struct {
	name     string
	modified time.Time
	mask     model.ObjMask
	root     driver.Driver
}

type virtualDirIndex struct {
	items  []virtualChildTemplate
	byName map[string]int
}

type storageRoutingSnapshot struct {
	mounts          map[string]*mountGroup
	virtualByPrefix map[string]*virtualDirIndex
}

type storageRegistry struct {
	m           generic_sync.MapOf[string, driver.Driver]
	routingMu   sync.Mutex
	routingSnap atomic.Pointer[storageRoutingSnapshot]
}

func (r *storageRegistry) Load(key string) (driver.Driver, bool) {
	return r.m.Load(key)
}

func (r *storageRegistry) Has(key string) bool {
	return r.m.Has(key)
}

func (r *storageRegistry) Values() []driver.Driver {
	return r.m.Values()
}

func (r *storageRegistry) Range(f func(key string, value driver.Driver) bool) {
	r.m.Range(f)
}

func (r *storageRegistry) Store(key string, value driver.Driver) {
	r.routingMu.Lock()
	r.m.Store(key, value)
	r.routingSnap.Store(nil)
	r.routingMu.Unlock()
}

func (r *storageRegistry) Delete(key string) {
	r.routingMu.Lock()
	r.m.Delete(key)
	r.routingSnap.Store(nil)
	r.routingMu.Unlock()
}

func (r *storageRegistry) getRoutingSnapshot() *storageRoutingSnapshot {
	if snap := r.routingSnap.Load(); snap != nil {
		return snap
	}
	r.routingMu.Lock()
	defer r.routingMu.Unlock()
	if snap := r.routingSnap.Load(); snap != nil {
		return snap
	}
	snap := r.buildRoutingSnapshotLocked()
	r.routingSnap.Store(snap)
	return snap
}

func (r *storageRegistry) buildRoutingSnapshotLocked() *storageRoutingSnapshot {
	type rawEntry struct {
		cleanMount string
		mountKey   string
		order      int
		modified   time.Time
		driver     driver.Driver
	}

	var entries []rawEntry
	r.m.Range(func(mountPath string, d driver.Driver) bool {
		cleanMount := utils.FixAndCleanPath(utils.GetActualMountPath(mountPath))
		var order int
		var modified time.Time
		mountKey := mountPath
		if s := d.GetStorage(); s != nil {
			order = s.Order
			modified = s.Modified
			if s.MountPath != "" {
				mountKey = s.MountPath
			}
		}
		entries = append(entries, rawEntry{
			cleanMount: cleanMount,
			mountKey:   mountKey,
			order:      order,
			modified:   modified,
			driver:     d,
		})
		return true
	})

	mounts := make(map[string]*mountGroup, len(entries))
	for _, e := range entries {
		mg := mounts[e.cleanMount]
		if mg == nil {
			counter, _ := balanceCounters.LoadOrStore(e.cleanMount, &atomic.Uint64{})
			mg = &mountGroup{
				actualMount: e.cleanMount,
				rr:          counter,
			}
			mounts[e.cleanMount] = mg
		}
		mg.drivers = append(mg.drivers, e.driver)
	}
	for _, mg := range mounts {
		if len(mg.drivers) > 1 {
			sort.Slice(mg.drivers, func(i, j int) bool {
				return mg.drivers[i].GetStorage().MountPath < mg.drivers[j].GetStorage().MountPath
			})
		}
	}

	slices.SortFunc(entries, func(a, b rawEntry) int {
		if a.order != b.order {
			return cmp.Compare(a.order, b.order)
		}
		return strings.Compare(a.mountKey, b.mountKey)
	})

	virtualByPrefix := make(map[string]*virtualDirIndex, len(entries))
	for _, e := range entries {
		if e.cleanMount == "/" {
			continue
		}
		for pos := 0; pos < len(e.cleanMount); {
			ancestorKey := "/"
			if pos > 0 {
				ancestorKey = e.cleanMount[:pos]
			}
			rest := e.cleanMount[pos+1:]
			if rest == "" {
				break
			}
			name, _, nested := strings.Cut(rest, "/")
			dirIdx := virtualByPrefix[ancestorKey]
			if dirIdx == nil {
				dirIdx = &virtualDirIndex{
					byName: make(map[string]int),
				}
				virtualByPrefix[ancestorKey] = dirIdx
			}
			i, found := dirIdx.byName[name]
			if !found {
				i = len(dirIdx.items)
				dirIdx.byName[name] = i
				dirIdx.items = append(dirIdx.items, virtualChildTemplate{
					name:     name,
					modified: e.modified,
					mask:     model.ReadOnly | model.Virtual,
				})
			}
			if !nested {
				dirIdx.items[i].mask = model.Locked | model.Virtual
				if dirIdx.items[i].root == nil {
					dirIdx.items[i].root = e.driver
				}
				break
			}
			pos += 1 + len(name)
		}
	}

	return &storageRoutingSnapshot{
		mounts:          mounts,
		virtualByPrefix: virtualByPrefix,
	}
}

// Although the driver type is stored,
// there is a storage in each driver,
// so it should actually be a storage, just wrapped by the driver
var storagesMap storageRegistry
var balanceCounters generic_sync.MapOf[string, *atomic.Uint64]

func GetAllStorages() []driver.Driver {
	return storagesMap.Values()
}

func HasStorage(mountPath string) bool {
	return storagesMap.Has(utils.FixAndCleanPath(mountPath))
}

func GetStorageByMountPath(mountPath string) (driver.Driver, error) {
	mountPath = utils.FixAndCleanPath(mountPath)
	storageDriver, ok := storagesMap.Load(mountPath)
	if !ok {
		return nil, errors.Errorf("no mount path for an storage is: %s", mountPath)
	}
	return storageDriver, nil
}

// CreateStorage Save the storage to database so storage can get an id
// then instantiate corresponding driver and save it in memory
func CreateStorage(ctx context.Context, storage model.Storage) (uint, error) {
	storage.Modified = time.Now()
	storage.MountPath = utils.FixAndCleanPath(storage.MountPath)
	var err error
	// check driver first
	driverName := storage.Driver
	driverNew, err := GetDriver(driverName)
	if err != nil {
		return 0, errors.WithMessage(err, "failed get driver new")
	}
	storageDriver := driverNew()
	// insert storage to database
	err = db.CreateStorage(&storage)
	if err != nil {
		return storage.ID, errors.WithMessage(err, "failed create storage in database")
	}
	// already has an id
	err = initStorage(ctx, storage, storageDriver)
	go callStorageHooks("add", storageDriver)
	if err != nil {
		return storage.ID, errors.Wrap(err, "failed init storage but storage is already created")
	}
	log.Debugf("storage %+v is created", storageDriver)
	return storage.ID, nil
}

// LoadStorage load exist storage in db to memory
func LoadStorage(ctx context.Context, storage model.Storage) error {
	storage.MountPath = utils.FixAndCleanPath(storage.MountPath)
	// check driver first
	driverName := storage.Driver
	driverNew, err := GetDriver(driverName)
	if err != nil {
		return errors.WithMessage(err, "failed get driver new")
	}
	storageDriver := driverNew()

	err = initStorage(ctx, storage, storageDriver)
	go callStorageHooks("add", storageDriver)
	log.Debugf("storage %+v is created", storageDriver)
	return err
}

func getCurrentGoroutineStack() string {
	buf := make([]byte, 1<<16)
	n := runtime.Stack(buf, false)
	return string(buf[:n])
}

// initStorage initialize the driver and store to storagesMap
func initStorage(ctx context.Context, storage model.Storage, storageDriver driver.Driver) (err error) {
	defer beginStorageDetailsChange(storage.MountPath)()
	storageDriver.SetStorage(storage)
	driverStorage := storageDriver.GetStorage()
	defer func() {
		if err := recover(); err != nil {
			errInfo := fmt.Sprintf("[panic] err: %v\nstack: %s\n", err, getCurrentGoroutineStack())
			log.Errorf("panic init storage: %s", errInfo)
			driverStorage.SetStatus(errInfo)
			MustSaveDriverStorage(storageDriver)
			storagesMap.Store(driverStorage.MountPath, storageDriver)
		}
	}()
	// Unmarshal Addition
	err = utils.Json.UnmarshalFromString(driverStorage.Addition, storageDriver.GetAddition())
	if err == nil {
		if ref, ok := storageDriver.(driver.Reference); ok {
			if strings.HasPrefix(driverStorage.Remark, "ref:/") {
				refMountPath := driverStorage.Remark
				i := strings.Index(refMountPath, "\n")
				if i > 0 {
					refMountPath = refMountPath[4:i]
				} else {
					refMountPath = refMountPath[4:]
				}
				var refStorage driver.Driver
				refStorage, err = GetStorageByMountPath(refMountPath)
				if err != nil {
					err = fmt.Errorf("ref: %w", err)
				} else {
					err = ref.InitReference(refStorage)
					if err != nil && errs.IsNotSupportError(err) {
						err = fmt.Errorf("ref: storage is not %s", storageDriver.Config().Name)
					}
				}
			}
		}
	}
	if err == nil {
		err = storageDriver.Init(ctx)
	}
	storagesMap.Store(driverStorage.MountPath, storageDriver)
	if err != nil {
		if IsUseOnlineAPI(storageDriver) {
			driverStorage.SetStatus(utils.SanitizeHTML(err.Error()))
		} else {
			driverStorage.SetStatus(err.Error())
		}
		err = errors.Wrap(err, "failed init storage")
	} else {
		driverStorage.SetStatus(WORK)
	}
	MustSaveDriverStorage(storageDriver)
	return err
}

func IsUseOnlineAPI(storageDriver driver.Driver) bool {
	v := reflect.ValueOf(storageDriver.GetAddition())
	if v.Kind() == reflect.Ptr {
		v = v.Elem()
	}
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return false
	}
	field_v := v.FieldByName("UseOnlineAPI")
	if !field_v.IsValid() {
		return false
	}
	if field_v.Kind() != reflect.Bool {
		return false
	}
	return field_v.Bool()
}

func EnableStorage(ctx context.Context, id uint) error {
	storage, err := db.GetStorageById(id)
	if err != nil {
		return errors.WithMessage(err, "failed get storage")
	}
	if !storage.Disabled {
		return errors.Errorf("this storage have enabled")
	}
	storage.Disabled = false
	err = db.UpdateStorage(storage)
	if err != nil {
		return errors.WithMessage(err, "failed update storage in db")
	}
	err = LoadStorage(ctx, *storage)
	if err != nil {
		return errors.WithMessage(err, "failed load storage")
	}
	return nil
}

func DisableStorage(ctx context.Context, id uint) error {
	storage, err := db.GetStorageById(id)
	if err != nil {
		return errors.WithMessage(err, "failed get storage")
	}
	if storage.Disabled {
		return errors.Errorf("this storage have disabled")
	}
	storageDriver, err := GetStorageByMountPath(storage.MountPath)
	if err != nil {
		return errors.WithMessage(err, "failed get storage driver")
	}
	defer beginStorageDetailsChange(storage.MountPath)()
	// drop the storage in the driver
	if err := storageDriver.Drop(ctx); err != nil {
		return errors.Wrap(err, "failed drop storage")
	}
	// delete the storage in the memory
	storage.Disabled = true
	storage.SetStatus(DISABLED)
	err = db.UpdateStorage(storage)
	if err != nil {
		return errors.WithMessage(err, "failed update storage in db")
	}
	storagesMap.Delete(storage.MountPath)
	go callStorageHooks("del", storageDriver)
	return nil
}

// UpdateStorage update storage
// get old storage first
// drop the storage then reinitialize
func UpdateStorage(ctx context.Context, storage model.Storage) error {
	oldStorage, err := db.GetStorageById(storage.ID)
	if err != nil {
		return errors.WithMessage(err, "failed get old storage")
	}
	if oldStorage.Driver != storage.Driver {
		return errors.Errorf("driver cannot be changed")
	}
	storage.Modified = time.Now()
	storage.MountPath = utils.FixAndCleanPath(storage.MountPath)
	err = db.UpdateStorage(&storage)
	if err != nil {
		return errors.WithMessage(err, "failed update storage in database")
	}
	if storage.Disabled {
		return nil
	}
	storageDriver, err := GetStorageByMountPath(oldStorage.MountPath)
	if err != nil {
		return errors.WithMessage(err, "failed get storage driver")
	}
	// Storage settings may change which objects are exposed at the same mount
	// path, so cached entries must be discarded before reinitializing the driver.
	Cache.DeleteDirectoryTree(storageDriver, "/")
	defer beginStorageDetailsChange(oldStorage.MountPath, storage.MountPath)()
	if oldStorage.MountPath != storage.MountPath {
		// mount path renamed, need to drop the storage
		storagesMap.Delete(oldStorage.MountPath)
	}
	err = storageDriver.Drop(ctx)
	if err != nil {
		return errors.Wrapf(err, "failed drop storage")
	}

	err = initStorage(ctx, storage, storageDriver)
	go callStorageHooks("update", storageDriver)
	log.Debugf("storage %+v is update", storageDriver)
	return err
}

func DeleteStorageById(ctx context.Context, id uint) error {
	storage, err := db.GetStorageById(id)
	if err != nil {
		return errors.WithMessage(err, "failed get storage")
	}
	var dropErr error = nil
	if !storage.Disabled {
		storageDriver, err := GetStorageByMountPath(storage.MountPath)
		if err != nil {
			return errors.WithMessage(err, "failed get storage driver")
		}
		defer beginStorageDetailsChange(storage.MountPath)()
		// drop the storage in the driver
		if err := storageDriver.Drop(ctx); err != nil {
			dropErr = errors.Wrapf(err, "failed drop storage")
		}
		// delete the storage in the memory
		storagesMap.Delete(storage.MountPath)
		Cache.DeleteDirectoryTree(storageDriver, "/")
		go callStorageHooks("del", storageDriver)
	}
	// delete the storage in the database
	if err := db.DeleteStorageById(id); err != nil {
		return errors.WithMessage(err, "failed delete storage in database")
	}
	return dropErr
}

// MustSaveDriverStorage call from specific driver
func MustSaveDriverStorage(driver driver.Driver) {
	err := saveDriverStorage(driver)
	if err != nil {
		log.Errorf("failed save driver storage: %s", err)
	}
}

// Retrying is required because several drivers persist rotating credentials
// here (115 Open, PikPak, OneDrive...). The server invalidates the previous
// token as soon as a new one is issued, so a lost write leaves the storage with
// a permanently unusable token once the process restarts.
const (
	storageSaveAttempts  = 5
	storageSaveBaseDelay = 200 * time.Millisecond
)

func isTransientDBError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "database table is locked")
}

func updateStorageWithRetry(storage *model.Storage) error {
	var err error
	delay := storageSaveBaseDelay
	for attempt := 0; attempt < storageSaveAttempts; attempt++ {
		if err = db.UpdateStorage(storage); err == nil {
			return nil
		}
		if !isTransientDBError(err) {
			return err
		}
		if attempt < storageSaveAttempts-1 {
			time.Sleep(delay)
			delay *= 2
		}
	}
	return err
}

func saveDriverStorage(driver driver.Driver) error {
	storage := driver.GetStorage()
	addition := driver.GetAddition()
	str, err := utils.Json.MarshalToString(addition)
	if err != nil {
		return errors.Wrap(err, "error while marshal addition")
	}
	storage.Addition = str
	err = updateStorageWithRetry(storage)
	if err != nil {
		return errors.WithMessage(err, "failed update storage in database")
	}
	return nil
}

func lookupMountGroup(cleanPath string) *mountGroup {
	snap := storagesMap.getRoutingSnapshot()
	if len(snap.mounts) == 0 {
		return nil
	}
	p := cleanPath
	for {
		if mg, ok := snap.mounts[p]; ok {
			return mg
		}
		if p == "/" {
			return nil
		}
		idx := strings.LastIndexByte(p, '/')
		if idx <= 0 {
			p = "/"
		} else {
			p = p[:idx]
		}
	}
}

// getStoragesByPath get storage by longest match path, contains balance storage.
// for example, there is /a/b,/a/c,/a/d/e,/a/d/e.balance
// getStoragesByPath(/a/d/e/f) => /a/d/e,/a/d/e.balance
func getStoragesByPath(path string) []driver.Driver {
	mg := lookupMountGroup(utils.FixAndCleanPath(path))
	if mg == nil {
		return nil
	}
	return mg.drivers
}

// GetStorageVirtualFilesByPath Obtain the virtual file generated by the storage according to the path
// for example, there are: /a/b,/a/c,/a/d/e,/a/b.balance1,/av
// GetStorageVirtualFilesByPath(/a) => b,c,d
func GetStorageVirtualFilesByPath(prefix string) []model.Obj {
	return getStorageVirtualFiles(context.Background(), prefix, false, false, "")
}

func getStorageVirtualFilesByPath(prefix string, rootCallback func(driver.Driver, model.Obj) model.Obj, filterByName string) []model.Obj {
	files := getStorageVirtualFiles(context.Background(), prefix, false, false, filterByName)
	if rootCallback == nil || len(files) == 0 {
		return files
	}
	key := utils.FixAndCleanPath(strings.TrimSuffix(prefix, "/"))
	dirIdx := storagesMap.getRoutingSnapshot().virtualByPrefix[key]
	if dirIdx == nil {
		return files
	}
	if filterByName != "" {
		if idx, ok := dirIdx.byName[filterByName]; ok && dirIdx.items[idx].root != nil {
			files[0] = rootCallback(dirIdx.items[idx].root, files[0])
		}
		return files
	}
	for i, item := range dirIdx.items {
		if i < len(files) && item.root != nil {
			files[i] = rootCallback(item.root, files[i])
		}
	}
	return files
}

func GetStorageVirtualFilesWithDetailsByPath(ctx context.Context, prefix string, hideDetails, refresh bool, filterByName string) []model.Obj {
	return getStorageVirtualFiles(ctx, prefix, !hideDetails, refresh, filterByName)
}

var emptyVirtualObjs = []model.Obj{}

func resolveVirtualRootDetails(ctx context.Context, d driver.Driver, obj model.Obj, refresh bool) model.Obj {
	ret := &model.ObjStorageDetails{
		Obj:            obj,
		StorageDetails: nil,
	}
	waitCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	details, err := GetStorageDetails(waitCtx, d, refresh)
	if err != nil && !errors.Is(err, errs.NotImplement) && !errors.Is(err, errs.StorageNotInit) &&
		!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		log.Errorf("failed get %s storage details: %+v", d.GetStorage().MountPath, err)
	}
	ret.StorageDetails = details
	return ret
}

func getStorageVirtualFiles(ctx context.Context, prefix string, withDetails, refresh bool, filterByName string) []model.Obj {
	if len(prefix) > 1 && prefix[len(prefix)-1] == '/' {
		prefix = prefix[:len(prefix)-1]
	}
	key := utils.FixAndCleanPath(prefix)
	snap := storagesMap.getRoutingSnapshot()
	dirIdx := snap.virtualByPrefix[key]
	if dirIdx == nil || len(dirIdx.items) == 0 {
		return emptyVirtualObjs
	}

	if filterByName != "" {
		idx, ok := dirIdx.byName[filterByName]
		if !ok {
			return emptyVirtualObjs
		}
		item := dirIdx.items[idx]
		obj := model.Obj(&model.Object{
			Name: item.name, Modified: item.modified, IsFolder: true, Mask: item.mask,
		})
		if withDetails && item.root != nil {
			obj = resolveVirtualRootDetails(ctx, item.root, obj, refresh)
		}
		return []model.Obj{obj}
	}

	n := len(dirIdx.items)
	backing := make([]model.Object, n)
	files := make([]model.Obj, n)
	for i, item := range dirIdx.items {
		backing[i] = model.Object{
			Name: item.name, Modified: item.modified, IsFolder: true, Mask: item.mask,
		}
		files[i] = &backing[i]
	}
	if !withDetails {
		return files
	}
	if n == 1 {
		if dirIdx.items[0].root != nil {
			files[0] = resolveVirtualRootDetails(ctx, dirIdx.items[0].root, files[0], refresh)
		}
		return files
	}
	// Finalize the slice before dispatching one writer per direct mount.
	var wg sync.WaitGroup
	for i, item := range dirIdx.items {
		if item.root != nil {
			d := item.root
			slot := &files[i]
			wg.Go(func() { *slot = resolveVirtualRootDetails(ctx, d, *slot, refresh) })
		}
	}
	wg.Wait()
	return files
}

// GetBalancedStorage get storage by path
func GetBalancedStorage(path string) driver.Driver {
	mg := lookupMountGroup(utils.FixAndCleanPath(path))
	if mg == nil {
		return nil
	}
	switch n := len(mg.drivers); n {
	case 0:
		return nil
	case 1:
		return mg.drivers[0]
	default:
		idx := int(mg.rr.Add(1) % uint64(n))
		return mg.drivers[idx]
	}
}
