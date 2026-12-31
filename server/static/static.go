package static

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	stdpath "path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/cache"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/public"
	"github.com/cloudwego/hertz/pkg/app"
	hutils "github.com/cloudwego/hertz/pkg/common/utils"
	"github.com/cloudwego/hertz/pkg/route"
)

type ManifestIcon struct {
	Src   string `json:"src"`
	Sizes string `json:"sizes,omitempty"`
	Type  string `json:"type,omitempty"`
}

type Manifest struct {
	Display  string         `json:"display"`
	Scope    string         `json:"scope"`
	StartURL string         `json:"start_url"`
	Name     string         `json:"name"`
	Icons    []ManifestIcon `json:"icons"`
}

var static fs.FS

func initStatic() {
	utils.Log.Debug("Initializing static file system...")
	if conf.Conf.DistDir == "" {
		dist, err := fs.Sub(public.Public, "dist")
		if err != nil {
			utils.Log.Fatalf("failed to read dist dir: %v", err)
		}
		static = dist
		utils.Log.Debug("Using embedded dist directory")
		return
	}
	static = os.DirFS(conf.Conf.DistDir)
	utils.Log.Infof("Using custom dist directory: %s", conf.Conf.DistDir)
}

func replaceStrings(content string, replacements map[string]string) string {
	for old, new := range replacements {
		content = strings.Replace(content, old, new, 1)
	}
	return content
}

func initIndex(siteConfig SiteConfig) {
	utils.Log.Debug("Initializing index.html...")
	if conf.Conf.DistDir == "" && conf.Conf.Cdn != "" && (conf.WebVersion == "" || conf.WebVersion == "beta" || conf.WebVersion == "dev" || conf.WebVersion == "rolling") {
		utils.Log.Infof("Fetching index.html from CDN: %s/index.html...", siteConfig.Cdn)
		resp, err := base.RestyClient.R().
			SetHeader("Accept", "text/html").
			Get(fmt.Sprintf("%s/index.html", siteConfig.Cdn))
		if err != nil {
			utils.Log.Fatalf("failed to fetch index.html from CDN: %v", err)
		}
		if resp.StatusCode() != http.StatusOK {
			utils.Log.Fatalf("failed to fetch index.html from CDN, status code: %d", resp.StatusCode())
		}
		conf.RawIndexHtml = string(resp.Body())
		utils.Log.Info("Successfully fetched index.html from CDN")
	} else {
		utils.Log.Debug("Reading index.html from static files system...")
		indexFile, err := static.Open("index.html")
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				utils.Log.Fatalf("index.html not exist, you may forget to put dist of frontend to public/dist")
			}
			utils.Log.Fatalf("failed to read index.html: %v", err)
		}
		defer func() {
			_ = indexFile.Close()
		}()
		index, err := io.ReadAll(indexFile)
		if err != nil {
			utils.Log.Fatalf("failed to read dist/index.html")
		}
		conf.RawIndexHtml = string(index)
		utils.Log.Debug("Successfully read index.html from static files system")
	}
	utils.Log.Debug("Replacing placeholders in index.html...")
	manifestPath := "/manifest.json"
	if siteConfig.BasePath != "/" {
		manifestPath = siteConfig.BasePath + "/manifest.json"
	}
	replaceMap := map[string]string{
		"cdn: undefined":        fmt.Sprintf("cdn: '%s'", siteConfig.Cdn),
		"base_path: undefined":  fmt.Sprintf("base_path: '%s'", siteConfig.BasePath),
		`href="/manifest.json"`: fmt.Sprintf(`href="%s"`, manifestPath),
	}
	conf.RawIndexHtml = replaceStrings(conf.RawIndexHtml, replaceMap)
	UpdateIndex()
}

type renderedHTML struct {
	index  string
	manage string
	footer string
}

var (
	indexUpdateMu   sync.RWMutex
	cacheWriteMu    sync.Mutex
	renderedState   atomic.Pointer[renderedHTML]
	lastCachedDir   string
	lastCachedFiles = make(map[string]string, 3)
)

func UpdateIndex() {
	utils.Log.Debug("Updating index.html with settings...")
	favicon := setting.GetStr(conf.Favicon)
	logo := strings.Split(setting.GetStr(conf.Logo), "\n")[0]
	title := setting.GetStr(conf.SiteTitle)
	customizeHead := setting.GetStr(conf.CustomizeHead)
	customizeFooter := setting.GetStr(conf.CustomizeFooter)
	customizeBody := setting.GetStr(conf.CustomizeBody)
	mainColor := setting.GetStr(conf.MainColor)
	replaceMap1 := map[string]string{
		"https://res.oplist.org/logo/logo.svg": favicon,
		"https://res.oplist.org/logo/logo.png": logo,
		"Loading...":                           title,
		"main_color: undefined":                fmt.Sprintf("main_color: '%s'", mainColor),
	}
	publicSettings, err := op.GetPublicSettingItems()
	if err != nil {
		utils.Log.Errorf("Failed to load public settings for index: %v", err)
		return
	}
	values := make(map[string]string, len(publicSettings))
	for _, item := range publicSettings {
		values[item.Key] = item.Value
	}
	payload, err := utils.Json.Marshal(values)
	if err != nil {
		utils.Log.Errorf("Failed to encode public settings: %v", err)
		return
	}
	injected := strings.Replace(conf.RawIndexHtml, "</head>", "<script>window.OPENLIST_SETTINGS="+string(payload)+";</script></head>", 1)
	manageHTML := replaceStrings(injected, replaceMap1)
	footerHTML := renderCustomizeFooter(customizeFooter)
	indexHTML := applyCustomHTML(manageHTML, customizeHead, footerHTML, customizeBody)
	state := &renderedHTML{
		index:  indexHTML,
		manage: manageHTML,
		footer: footerHTML,
	}

	// Publish in-memory HTML immediately without holding any lock during disk I/O.
	indexUpdateMu.Lock()
	conf.ManageHtml = manageHTML
	conf.IndexHtml = indexHTML
	renderedState.Store(state)
	indexUpdateMu.Unlock()

	writeWebCache(nil)
	utils.Log.Debug("Index.html update completed")
}

func writeWebCache(state *renderedHTML) {
	cacheWriteMu.Lock()
	defer cacheWriteMu.Unlock()
	if state == nil {
		state = renderedState.Load()
		if state == nil {
			return
		}
	}
	dir := filepath.Join(conf.DataDir, "cache", "web")
	if lastCachedDir != dir {
		clear(lastCachedFiles)
		lastCachedDir = dir
	}
	files := [3]struct {
		name    string
		content string
	}{
		{name: "index.html", content: state.index},
		{name: "manage.html", content: state.manage},
		{name: "footer.html", content: state.footer},
	}
	for _, f := range files {
		if prev, ok := lastCachedFiles[f.name]; ok && prev == f.content {
			continue
		}
		if err := cacheHTML(f.name, f.content); err != nil {
			utils.Log.Errorf("Failed to cache %s: %v", f.name, err)
			continue
		}
		lastCachedFiles[f.name] = f.content
	}
}

func renderCustomizeFooter(content string) string {
	if strings.TrimSpace(content) == "" {
		return ""
	}
	return `<footer class="custom-footer" style="position:relative;z-index:1;width:100%;padding:0 1rem 1rem;text-align:center;font-size:0.875rem;">` + content + `</footer>`
}

func applyCustomHTML(manageHTML, customizeHead, footerHTML, customizeBody string) string {
	const (
		headMarker   = "<!-- customize head -->"
		footerMarker = "<!-- customize footer -->"
		bodyMarker   = "<!-- customize body -->"
	)
	type replacement struct {
		pos int
		end int
		val string
	}
	var reps [3]replacement
	n := 0
	for _, pair := range [3]struct{ marker, val string }{
		{headMarker, customizeHead},
		{footerMarker, footerHTML},
		{bodyMarker, customizeBody},
	} {
		if idx := strings.Index(manageHTML, pair.marker); idx >= 0 {
			reps[n] = replacement{pos: idx, end: idx + len(pair.marker), val: pair.val}
			n++
		}
	}
	if n == 0 {
		return manageHTML
	}
	// Insertion sort on up to 3 items to support arbitrary marker ordering without allocating.
	for i := 1; i < n; i++ {
		cur := reps[i]
		j := i - 1
		for j >= 0 && reps[j].pos > cur.pos {
			reps[j+1] = reps[j]
			j--
		}
		reps[j+1] = cur
	}
	total := len(manageHTML)
	for i := 0; i < n; i++ {
		total += len(reps[i].val) - (reps[i].end - reps[i].pos)
	}
	var b strings.Builder
	b.Grow(total)
	cursor := 0
	for i := 0; i < n; i++ {
		b.WriteString(manageHTML[cursor:reps[i].pos])
		b.WriteString(reps[i].val)
		cursor = reps[i].end
	}
	b.WriteString(manageHTML[cursor:])
	return b.String()
}

func cacheHTML(name, content string) error {
	dir := filepath.Join(conf.DataDir, "cache", "web")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".html-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.WriteString(content); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, name))
}

func manifestIcon(src string) ManifestIcon {
	icon := ManifestIcon{Src: src, Sizes: "any"}
	u, err := url.Parse(src)
	if err != nil {
		return icon
	}
	mimeType := utils.GetMimeType(u.Path)
	if strings.HasPrefix(mimeType, "image/") {
		icon.Type = mimeType
	}
	return icon
}

func ManifestJSON(ctx context.Context, c *app.RequestContext) {
	siteConfig := getSiteConfig()
	siteTitle := setting.GetStr(conf.SiteTitle)
	logoSetting := setting.GetStr(conf.Logo)
	logoUrl := strings.Split(logoSetting, "\n")[0]
	basePath := siteConfig.BasePath

	manifest := Manifest{
		Display:  "standalone",
		Scope:    basePath,
		StartURL: basePath,
		Name:     siteTitle,
		Icons:    []ManifestIcon{manifestIcon(logoUrl)},
	}

	c.Header("Content-Type", "application/json")
	c.Header("Cache-Control", "public, max-age=3600")
	data, err := utils.Json.Marshal(manifest)
	if err != nil {
		utils.Log.Errorf("Failed to encode manifest.json: %v", err)
		c.JSON(http.StatusInternalServerError, hutils.H{"error": "Failed to generate manifest"})
		return
	}
	etag := cache.ComputeETag(string(data))
	c.Header("ETag", etag)
	if cache.MatchesETag(string(c.GetHeader("If-None-Match")), etag) {
		c.Response.Header.SetStatusCode(http.StatusNotModified)
		c.Response.SkipBody = true
		return
	}
	c.Data(http.StatusOK, "application/json", data)
}

func serveStaticFileFS(sub fs.FS) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		rawPath := strings.TrimPrefix(stdpath.Clean("/"+c.Param("filepath")), "/")
		if rawPath == "" || rawPath == "." || strings.HasPrefix(rawPath, "..") {
			c.Status(http.StatusNotFound)
			return
		}
		f, err := sub.Open(rawPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				c.Status(http.StatusNotFound)
				return
			}
			c.Status(http.StatusInternalServerError)
			return
		}
		info, err := f.Stat()
		if err != nil || info.IsDir() {
			_ = f.Close()
			c.Status(http.StatusNotFound)
			return
		}

		c.Header("Cache-Control", "public, max-age=15552000")
		size := info.Size()
		modTime := info.ModTime().UTC()
		etag := fmt.Sprintf(`"%x-%x"`, modTime.Unix(), size)
		c.Header("ETag", etag)
		if !modTime.IsZero() && !modTime.Equal(time.Unix(0, 0).UTC()) {
			c.Header("Last-Modified", modTime.Format(http.TimeFormat))
		}

		if cache.MatchesETag(string(c.GetHeader("If-None-Match")), etag) {
			_ = f.Close()
			c.Response.Header.SetStatusCode(http.StatusNotModified)
			c.Response.SkipBody = true
			return
		}
		if !modTime.IsZero() && !modTime.Equal(time.Unix(0, 0).UTC()) {
			if ims := string(c.GetHeader("If-Modified-Since")); ims != "" {
				if t, parseErr := http.ParseTime(ims); parseErr == nil && !modTime.Truncate(time.Second).After(t.UTC()) {
					_ = f.Close()
					c.Response.Header.SetStatusCode(http.StatusNotModified)
					c.Response.SkipBody = true
					return
				}
			}
		}

		contentType := utils.GetMimeType(info.Name())
		c.Response.Header.Set("Content-Type", contentType)
		c.Response.Header.Set("Content-Length", strconv.FormatInt(size, 10))
		c.Response.Header.SetStatusCode(http.StatusOK)

		if string(c.Request.Method()) == http.MethodHead {
			_ = f.Close()
			c.Response.SkipBody = true
			return
		}
		c.Response.SetBodyStream(f, int(size))
	}
}

func Static(r *route.RouterGroup, noRoute func(handlers ...app.HandlerFunc)) {
	utils.Log.Debug("Setting up static routes...")
	siteConfig := getSiteConfig()
	initStatic()
	initIndex(siteConfig)
	folders := []string{"assets", "images", "streamer", "static"}

	if conf.Conf.Cdn == "" {
		utils.Log.Debug("Setting up static file serving...")
		for _, folder := range folders {
			sub, err := fs.Sub(static, folder)
			if err != nil {
				utils.Log.Fatalf("can't find folder: %s", folder)
			}
			utils.Log.Debugf("Setting up route for folder: %s", folder)
			fsHandler := serveStaticFileFS(sub)
			r.GET(fmt.Sprintf("/%s/*filepath", folder), fsHandler)
			r.HEAD(fmt.Sprintf("/%s/*filepath", folder), fsHandler)
		}
	} else {
		for _, folder := range folders {
			r.GET(fmt.Sprintf("/%s/*filepath", folder), func(ctx context.Context, c *app.RequestContext) {
				fp := c.Param("filepath")
				c.Redirect(http.StatusFound, []byte(fmt.Sprintf("%s/%s%s", siteConfig.Cdn, folder, fp)))
			})
		}
	}

	utils.Log.Debug("Setting up catch-all route...")
	noRoute(func(ctx context.Context, c *app.RequestContext) {
		method := string(c.Request.Method())
		if method != "GET" && method != "POST" {
			c.Status(405)
			return
		}
		c.Header("Content-Type", "text/html")
		c.Status(200)
		isManage := strings.HasPrefix(string(c.URI().Path()), "/@manage")
		if state := renderedState.Load(); state != nil {
			if isManage {
				c.SetBodyString(state.manage)
			} else {
				c.SetBodyString(state.index)
			}
			return
		}
		indexUpdateMu.RLock()
		html := conf.IndexHtml
		if isManage {
			html = conf.ManageHtml
		}
		indexUpdateMu.RUnlock()
		c.SetBodyString(html)
	})
}
