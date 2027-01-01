package conf

import (
	"net/url"
	"regexp"
	"sync"
	"sync/atomic"
)

var (
	BuiltAt    string = "unknown"
	GitAuthor  string = "unknown"
	GitCommit  string = "unknown"
	Version    string = "dev"
	WebVersion string = "rolling"
)

var (
	Conf       *Config
	URL        *url.URL
	ConfigPath string
	// DataDir 程序数据目录（绝对路径），用于运行时文件（如本地缩略图）
	DataDir string = "data"
)

var SlicesMap = make(map[string][]string)
var FilenameCharMap = make(map[string]string)
var PrivacyReg []*regexp.Regexp

// TypeMaps holds immutable O(1) extension lookup tables derived from SlicesMap.
type TypeMaps struct {
	FileType       map[string]int
	ProxyExt       map[string]struct{}
	ProxyOrTextExt map[string]struct{}
}

var ActiveTypeMaps atomic.Pointer[TypeMaps]

// RebuildTypeMaps publishes a fresh immutable TypeMaps snapshot from SlicesMap.
func RebuildTypeMaps() {
	audio := SlicesMap[AudioTypes]
	video := SlicesMap[VideoTypes]
	image := SlicesMap[ImageTypes]
	text := SlicesMap[TextTypes]
	proxy := SlicesMap[ProxyTypes]

	fileType := make(map[string]int, len(audio)+len(video)+len(image)+len(text))
	// Insert in reverse precedence order so Audio > Video > Image > Text matches GetFileType.
	for _, ext := range text {
		fileType[ext] = TEXT
	}
	for _, ext := range image {
		fileType[ext] = IMAGE
	}
	for _, ext := range video {
		fileType[ext] = VIDEO
	}
	for _, ext := range audio {
		fileType[ext] = AUDIO
	}

	proxyExt := make(map[string]struct{}, len(proxy))
	proxyOrText := make(map[string]struct{}, len(proxy)+len(text))
	for _, ext := range proxy {
		proxyExt[ext] = struct{}{}
		proxyOrText[ext] = struct{}{}
	}
	for _, ext := range text {
		proxyOrText[ext] = struct{}{}
	}

	ActiveTypeMaps.Store(&TypeMaps{
		FileType:       fileType,
		ProxyExt:       proxyExt,
		ProxyOrTextExt: proxyOrText,
	})
}

var (
	// 在HybridCache中使用[]byte缓存数据流的限制，内存为Go自动管理，直到GC
	AutoMemoryLimit uint64 = 4 * 1024 * 1024
	// 最小空闲内存，当内存不足时，HybridCache会回退到文件缓存。
	// 如果为0，HybridCache会使用文件缓存，不占用内存。
	MinFreeMemory uint64 = 16 * 1024 * 1024
	// 限制HybridCache手动管理内存单次的扩容大小，超过该阈值将分多次扩容。
	// MinFreeMemory大于0时，也限制 Downloader 的PartSize
	MaxBlockLimit uint64 = 16 * 1024 * 1024

	effectiveMemoryTotal atomic.Uint64
)

// SetEffectiveMemoryTotal overrides the effective memory ceiling (0 clears the
// override and re-detects from the live host/cgroup environment) and refreshes
// the active RuntimeProfile.
func SetEffectiveMemoryTotal(bytes uint64) {
	effectiveMemoryTotal.Store(bytes)
	RefreshRuntimeProfile()
}

// GetEffectiveMemoryTotal returns the detected or overridden effective memory ceiling in bytes.
func GetEffectiveMemoryTotal() uint64 {
	if v := effectiveMemoryTotal.Load(); v > 0 {
		return v
	}
	return ActiveRuntimeProfile().EffectiveMemory
}

var (
	RawIndexHtml string
	ManageHtml   string
	IndexHtml    string
)

var (
	// StoragesLoaded loaded success if empty
	StoragesLoaded     = false
	storagesLoadMu     sync.RWMutex
	storagesLoadSignal chan struct{} = make(chan struct{})
)

func StoragesLoadSignal() <-chan struct{} {
	storagesLoadMu.RLock()
	ch := storagesLoadSignal
	storagesLoadMu.RUnlock()
	return ch
}
func SendStoragesLoadedSignal() {
	storagesLoadMu.Lock()
	select {
	case <-storagesLoadSignal:
		// already closed
	default:
		StoragesLoaded = true
		close(storagesLoadSignal)
	}
	storagesLoadMu.Unlock()
}
func ResetStoragesLoadSignal() {
	storagesLoadMu.Lock()
	select {
	case <-storagesLoadSignal:
		StoragesLoaded = false
		storagesLoadSignal = make(chan struct{})
	default:
		// not closed -> nothing to do
	}
	storagesLoadMu.Unlock()
}
