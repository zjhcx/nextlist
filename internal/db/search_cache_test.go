package db

import (
	"fmt"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func openIndexDB(t testing.TB, file string) func() {
	t.Helper()
	d, err := gorm.Open(sqlite.Open(file), &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "ol_"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.AutoMigrate(&model.SearchNode{}); err != nil {
		t.Fatal(err)
	}
	conn, err := d.DB()
	if err != nil {
		t.Fatal(err)
	}
	old := db
	db = d
	return func() { db = old; conn.Close() }
}

func seedDirectory(t testing.TB, n int) []model.Obj {
	t.Helper()
	nodes := make([]model.SearchNode, n)
	objs := make([]model.Obj, n)
	for i := range n {
		name := strconv.Itoa(i)
		nodes[i] = model.SearchNode{Parent: "/files", Name: name}
		objs[i] = &model.Object{Name: name}
	}
	if err := BatchCreateSearchNodes(&nodes); err != nil {
		t.Fatal(err)
	}
	return objs
}

func TestSearchCacheReopenAndInvalidate(t *testing.T) {
	file := filepath.Join(t.TempDir(), "index.db")
	closeDB := openIndexDB(t, file)
	defer func() { closeDB() }()
	objs := seedDirectory(t, 300)
	c := &SearchIndexCache{}
	check := func(wantMatched, wantRead bool) {
		t.Helper()
		names, matched, err := c.IndexedNames(t.Context(), "/files", objs)
		if err != nil || matched != wantMatched || (names != nil) != wantRead {
			t.Fatalf("names=%d match=%v err=%v", len(names), matched, err)
		}
	}
	check(true, true)
	closeDB()
	closeDB = openIndexDB(t, file)
	c = &SearchIndexCache{}
	check(true, false)
	if err := CreateSearchNode(&model.SearchNode{Parent: "/other", Name: "unrelated"}); err != nil {
		t.Fatal(err)
	}
	check(true, false)
	if err := CreateSearchNode(&model.SearchNode{Parent: "/files", Name: "new"}); err != nil {
		t.Fatal(err)
	}
	check(false, true)
	objs = append(objs, &model.Object{Name: "new"})
	check(true, true)
	if err := db.Model(&model.SearchNode{}).Where("name = ?", "new").Update("name", "renamed").Error; err != nil {
		t.Fatal(err)
	}
	check(false, true)
	objs[len(objs)-1] = &model.Object{Name: "renamed"}
	check(true, true)
	if err := ClearSearchNodes(); err != nil {
		t.Fatal(err)
	}
	if names, match, err := c.IndexedNames(t.Context(), "/files", objs); err != nil || match || len(names) != 0 {
		t.Fatal("cleared index produced a cache hit", err)
	}
}

func TestSearchCacheReadOnlyFallback(t *testing.T) {
	defer openIndexDB(t, filepath.Join(t.TempDir(), "readonly.db"))()
	objs := seedDirectory(t, 256)
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	if err := db.Exec("PRAGMA query_only=ON").Error; err != nil {
		t.Fatal(err)
	}
	c := &SearchIndexCache{}
	for range 2 {
		names, matched, err := c.IndexedNames(t.Context(), "/files", objs)
		if err != nil || matched || len(names) != len(objs) {
			t.Fatalf("failed to fall back to indexed names: %d %v %v", len(names), matched, err)
		}
	}
}

func BenchmarkIndexedNames(b *testing.B) {
	for _, n := range []int{256, 10000} {
		for _, cache := range []bool{false, true} {
			b.Run(fmt.Sprintf("%d/cache=%t", n, cache), func(b *testing.B) {
				defer openIndexDB(b, filepath.Join(b.TempDir(), "index.db"))()
				objs := seedDirectory(b, n)
				var c *SearchIndexCache
				if cache {
					c = &SearchIndexCache{}
				}
				if _, _, err := c.IndexedNames(b.Context(), "/files", objs); err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				for b.Loop() {
					if _, hit, err := c.IndexedNames(b.Context(), "/files", objs); err != nil || hit != cache {
						b.Fatal(hit, err)
					}
				}
			})
		}
	}
}
