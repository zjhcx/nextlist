package webdav

import (
	"context"
	"encoding/xml"
	"errors"
	"path/filepath"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestLockRootHref(t *testing.T) {
	testCases := []struct {
		prefix, basePath, root string
		isDir                  bool
		want                   string
	}{
		{"/dav", "/storage", "/storage/lock-probe", true, "/dav/lock-probe/"},
		{"/dav", "/storage", "/storage/a.txt", false, "/dav/a.txt"},
		{"/dav", "/", "/storage/a.txt", false, "/dav/storage/a.txt"},
		{"/dav", "/storage", "/storage", true, "/dav/"},
		{"", "/", "/", true, "/"},
		{"/dav", "/", "/new folder/文件.txt", false, "/dav/new%20folder/%E6%96%87%E4%BB%B6.txt"},
	}
	for _, tc := range testCases {
		got := lockRootHref(tc.prefix, tc.basePath, tc.root, tc.isDir)
		if got != tc.want {
			t.Errorf("lockRootHref(%q, %q, %q, %v) = %q, want %q", tc.prefix, tc.basePath, tc.root, tc.isDir, got, tc.want)
		}
	}
}

func setupWebDAVDB(t testing.TB) *gorm.DB {
	t.Helper()
	tmpDir := t.TempDir()
	old := conf.Conf
	t.Cleanup(func() { conf.Conf = old })
	conf.Conf = conf.DefaultConfig(tmpDir)
	dbPath := filepath.Join(tmpDir, "data.db")
	database, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := database.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		_ = sqlDB.Close()
	})
	db.Init(database)
	return database
}

func countWebDAVQueries(t testing.TB) *int {
	t.Helper()
	database := setupWebDAVDB(t)
	var queries int
	if err := database.Callback().Query().After("gorm:query").Register("test:count_queries", func(*gorm.DB) {
		queries++
	}); err != nil {
		t.Fatal(err)
	}
	return &queries
}

func TestWebDAVAllpropSingleQuery(t *testing.T) {
	queries := countWebDAVQueries(t)
	row := model.WebDAVProperty{Path: "/dir", Namespace: "urn:test", Name: "label", Lang: "en", InnerXML: []byte("<b>one</b>")}
	if err := db.GetDb().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	label := xml.Name{Space: row.Namespace, Local: row.Name}
	missing := xml.Name{Space: row.Namespace, Local: "missing"}
	ctx := context.WithValue(t.Context(), conf.UserAgentKey, "webdav-test")
	got, err := allprop(ctx, nil, row.Path, &model.Object{Name: "dir", IsFolder: true}, []xml.Name{label, missing})
	if err != nil {
		t.Fatal(err)
	}
	if *queries != 1 {
		t.Fatalf("got %d queries, want 1", *queries)
	}
	if len(got) != 2 || got[0].Status != 200 || got[1].Status != 404 || len(got[1].Props) != 1 || got[1].Props[0].XMLName != missing {
		t.Fatalf("unexpected propstats: %#v", got)
	}
	var found int
	for _, p := range got[0].Props {
		if p.XMLName == label {
			found++
			if p.Lang != row.Lang || string(p.InnerXML) != string(row.InnerXML) {
				t.Fatalf("unexpected custom property: %#v", p)
			}
		}
	}
	if found != 1 {
		t.Fatalf("found %d copies of included property, want 1", found)
	}
}

func BenchmarkWebDAVAllprop(b *testing.B) {
	queries := countWebDAVQueries(b)
	ctx := context.WithValue(b.Context(), conf.UserAgentKey, "webdav-test")
	obj := &model.Object{Name: "dir", IsFolder: true}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := allprop(ctx, nil, "/dir", obj, nil); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(*queries)/float64(b.N), "queries/op")
}

func TestDeadPropsTransactionContextCancelDoesNotPoisonPool(t *testing.T) {
	setupWebDAVDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	err := withDeadPropsTransaction(ctx, func(tx *gorm.DB) error {
		if err := tx.Create(&model.WebDAVProperty{
			Path:      "/canceled",
			Namespace: "urn:test",
			Name:      "prop",
			InnerXML:  []byte("<prop>1</prop>"),
		}).Error; err != nil {
			return err
		}
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("withDeadPropsTransaction error = %v, want context.Canceled", err)
	}

	// Subsequent transaction on the same single-connection pool must succeed
	// without "cannot start a transaction within a transaction" or SQLITE_BUSY.
	err = withDeadPropsTransaction(context.Background(), func(tx *gorm.DB) error {
		return tx.Create(&model.WebDAVProperty{
			Path:      "/committed",
			Namespace: "urn:test",
			Name:      "prop",
			InnerXML:  []byte("<prop>2</prop>"),
		}).Error
	})
	if err != nil {
		t.Fatalf("subsequent withDeadPropsTransaction failed: %v", err)
	}

	canceledProps, err := getDeadProps(context.Background(), "/canceled")
	if err != nil {
		t.Fatal(err)
	}
	if len(canceledProps) != 0 {
		t.Fatalf("canceled transaction row was not rolled back: %v", canceledProps)
	}

	committedProps, err := getDeadProps(context.Background(), "/committed")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := committedProps[xml.Name{Space: "urn:test", Local: "prop"}]; !ok || string(got.InnerXML) != "<prop>2</prop>" {
		t.Fatalf("committed property = %#v, found=%v", got, ok)
	}
}

func TestWebDAVLiveOnlyPropsZeroQueries(t *testing.T) {
	queries := countWebDAVQueries(t)
	ctx := context.WithValue(t.Context(), conf.UserAgentKey, "Microsoft-WebDAV-MiniRedir/10.0")
	liveList := []xml.Name{
		{Space: "DAV:", Local: "resourcetype"},
		{Space: "DAV:", Local: "displayname"},
		{Space: "DAV:", Local: "getcontentlength"},
		{Space: "DAV:", Local: "getlastmodified"},
		{Space: "DAV:", Local: "creationdate"},
		{Space: "DAV:", Local: "getetag"},
	}
	got, err := props(ctx, nil, "/dir/file.txt", &model.Object{Name: "file.txt", Size: 42}, liveList)
	if err != nil {
		t.Fatal(err)
	}
	if *queries != 0 {
		t.Fatalf("live-only props executed %d SQL queries, want 0", *queries)
	}
	if len(got) != 1 || got[0].Status != 200 || len(got[0].Props) != len(liveList) {
		t.Fatalf("unexpected live propstats: %#v", got)
	}
}

func TestWebDAVPreloadDeadPropsSubtree(t *testing.T) {
	queries := countWebDAVQueries(t)
	rows := []model.WebDAVProperty{
		{Path: "/dir", Namespace: "urn:test", Name: "root", InnerXML: []byte("r")},
		{Path: "/dir/a.txt", Namespace: "urn:test", Name: "child", InnerXML: []byte("a")},
		{Path: "/dir_other/b.txt", Namespace: "urn:test", Name: "sibling", InnerXML: []byte("b")},
	}
	for i := range rows {
		if err := db.GetDb().Create(&rows[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	*queries = 0
	byPath, err := preloadDeadProps(t.Context(), "/dir", true)
	if err != nil {
		t.Fatal(err)
	}
	if *queries != 1 {
		t.Fatalf("preloadDeadProps executed %d SQL queries, want 1", *queries)
	}
	if len(byPath) != 2 || byPath["/dir_other/b.txt"] != nil {
		t.Fatalf("unexpected preloaded paths: %#v", byPath)
	}
	if string(byPath["/dir/a.txt"][xml.Name{Space: "urn:test", Local: "child"}].InnerXML) != "a" {
		t.Fatalf("missing child dead property: %#v", byPath["/dir/a.txt"])
	}
}

func BenchmarkWebDAVLiveProps(b *testing.B) {
	queries := countWebDAVQueries(b)
	ctx := context.WithValue(b.Context(), conf.UserAgentKey, "rclone/v1.75")
	obj := &model.Object{Name: "movie.mp4", Size: 1048576}
	liveList := []xml.Name{
		{Space: "DAV:", Local: "resourcetype"},
		{Space: "DAV:", Local: "getcontentlength"},
		{Space: "DAV:", Local: "getlastmodified"},
		{Space: "DAV:", Local: "getetag"},
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := props(ctx, nil, "/movies/movie.mp4", obj, liveList); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(*queries)/float64(b.N), "queries/op")
}
