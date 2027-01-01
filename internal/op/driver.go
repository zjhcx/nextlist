package op

import (
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
)

type DriverConstructor func() driver.Driver

var (
	driverMu        sync.RWMutex
	driverMap       = map[string]DriverConstructor{}
	driverInfoMap   map[string]driver.Info
	driverInfoAllOK bool
)

func RegisterDriver(driverCtor DriverConstructor) {
	tempDriver := driverCtor()
	tempConfig := tempDriver.Config()
	driverMu.Lock()
	driverMap[tempConfig.Name] = driverCtor
	if driverInfoMap != nil {
		delete(driverInfoMap, tempConfig.Name)
		driverInfoAllOK = false
	}
	driverMu.Unlock()
}

func GetDriver(name string) (DriverConstructor, error) {
	driverMu.RLock()
	n, ok := driverMap[name]
	driverMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("no driver named: %s", name)
	}
	return n, nil
}

func GetDriverNames() []string {
	driverMu.RLock()
	defer driverMu.RUnlock()
	driverNames := make([]string, 0, len(driverMap))
	for k := range driverMap {
		driverNames = append(driverNames, k)
	}
	return driverNames
}

func buildDriverInfo(ctor DriverConstructor) driver.Info {
	tempDriver := ctor()
	cfg := tempDriver.Config()
	tAddition := reflect.TypeOf(tempDriver.GetAddition())
	for tAddition.Kind() == reflect.Pointer {
		tAddition = tAddition.Elem()
	}
	return driver.Info{
		Common:     getMainItems(cfg),
		Additional: getAdditionalItems(tAddition, cfg.DefaultRoot),
		Config:     cfg,
	}
}

func GetDriverInfo(name string) (driver.Info, bool) {
	driverMu.RLock()
	if driverInfoMap != nil {
		if info, ok := driverInfoMap[name]; ok {
			driverMu.RUnlock()
			return info, true
		}
	}
	ctor, ok := driverMap[name]
	driverMu.RUnlock()
	if !ok {
		return driver.Info{}, false
	}

	info := buildDriverInfo(ctor)
	driverMu.Lock()
	if driverInfoMap == nil {
		driverInfoMap = make(map[string]driver.Info, 4)
	}
	driverInfoMap[name] = info
	driverMu.Unlock()
	return info, true
}

func GetDriverInfoMap() map[string]driver.Info {
	driverMu.RLock()
	if driverInfoAllOK && driverInfoMap != nil {
		res := driverInfoMap
		driverMu.RUnlock()
		return res
	}
	driverMu.RUnlock()

	driverMu.Lock()
	defer driverMu.Unlock()
	if driverInfoAllOK && driverInfoMap != nil {
		return driverInfoMap
	}
	if driverInfoMap == nil {
		driverInfoMap = make(map[string]driver.Info, len(driverMap))
	}
	for name, ctor := range driverMap {
		if _, exists := driverInfoMap[name]; !exists {
			driverInfoMap[name] = buildDriverInfo(ctor)
		}
	}
	driverInfoAllOK = true
	return driverInfoMap
}

func getMainItems(config driver.Config) []driver.Item {
	items := []driver.Item{{
		Name:     "mount_path",
		Type:     conf.TypeString,
		Required: true,
		Help:     "The path you want to mount to, it is unique and cannot be repeated",
	}, {
		Name: "order",
		Type: conf.TypeNumber,
		Help: "use to sort",
	}, {
		Name: "remark",
		Type: conf.TypeText,
	}}
	if !config.NoCache {
		items = append(items, driver.Item{
			Name:     "cache_expiration",
			Type:     conf.TypeNumber,
			Default:  "30",
			Required: true,
			Help:     "The cache expiration time for this storage",
		})
		items = append(items, driver.Item{
			Name:     "custom_cache_policies",
			Type:     conf.TypeText,
			Default:  "",
			Required: false,
			Help:     "The cache expiration rules for this storage",
		})
	}
	if config.MustProxy() {
		items = append(items, driver.Item{
			Name:     "webdav_policy",
			Type:     conf.TypeSelect,
			Default:  "native_proxy",
			Options:  "use_proxy_url,native_proxy",
			Required: true,
		})
	} else {
		if config.DefaultProxy() {
			items = append(items, []driver.Item{{
				Name:    "web_proxy",
				Type:    conf.TypeBool,
				Default: "true",
			}, {
				Name:     "webdav_policy",
				Type:     conf.TypeSelect,
				Options:  "302_redirect,use_proxy_url,native_proxy",
				Default:  "native_proxy",
				Required: true,
			},
			}...)
		} else {
			items = append(items, []driver.Item{{
				Name: "web_proxy",
				Type: conf.TypeBool,
			}, {
				Name:     "webdav_policy",
				Type:     conf.TypeSelect,
				Options:  "302_redirect,use_proxy_url,native_proxy",
				Default:  "302_redirect",
				Required: true,
			},
			}...)
		}
		if config.ProxyRangeOption {
			item := driver.Item{
				Name: "proxy_range",
				Type: conf.TypeBool,
				Help: "Need to enable proxy",
			}
			if config.Name == "139Yun" {
				item.Default = "true"
			}
			items = append(items, item)
		}
	}
	items = append(items, driver.Item{
		Name: "down_proxy_url",
		Type: conf.TypeText,
	})
	items = append(items, driver.Item{
		Name:    "disable_proxy_sign",
		Type:    conf.TypeBool,
		Default: "false",
		Help:    "Disable sign for Download proxy URL",
	})
	if config.LocalSort {
		items = append(items, []driver.Item{{
			Name:    "order_by",
			Type:    conf.TypeSelect,
			Options: "name,size,modified",
		}, {
			Name:    "order_direction",
			Type:    conf.TypeSelect,
			Options: "asc,desc",
		}}...)
	}
	items = append(items, driver.Item{
		Name:    "extract_folder",
		Type:    conf.TypeSelect,
		Options: "front,back",
	})
	items = append(items, driver.Item{
		Name:     "disable_index",
		Type:     conf.TypeBool,
		Default:  "false",
		Required: true,
	})
	items = append(items, driver.Item{
		Name:     "enable_sign",
		Type:     conf.TypeBool,
		Default:  "false",
		Required: true,
	})
	return items
}
func getAdditionalItems(t reflect.Type, defaultRoot string) []driver.Item {
	var items []driver.Item
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.Type.Kind() == reflect.Struct {
			items = append(items, getAdditionalItems(field.Type, defaultRoot)...)
			continue
		}
		tag := field.Tag
		ignore, ok1 := tag.Lookup("ignore")
		name, ok2 := tag.Lookup("json")
		if (ok1 && ignore == "true") || !ok2 {
			continue
		}
		item := driver.Item{
			Name:     name,
			Type:     strings.ToLower(field.Type.Name()),
			Default:  tag.Get("default"),
			Options:  tag.Get("options"),
			Required: tag.Get("required") == "true",
			Help:     tag.Get("help"),
		}
		if tag.Get("type") != "" {
			item.Type = tag.Get("type")
		}
		if item.Name == "root_folder_id" || item.Name == "root_folder_path" {
			if item.Default == "" {
				item.Default = defaultRoot
			}
			item.Required = item.Default != ""
		}
		// set default type to string
		if item.Type == "" {
			item.Type = "string"
		}
		items = append(items, item)
	}
	return items
}
