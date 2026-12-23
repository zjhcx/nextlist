package op

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"gorm.io/gorm"
)

func TestMetaFold(t *testing.T) {
	paths := []string{"/A", "/a", "/Σ", "/ς", "/σ", "/S", "/s", "/ſ", "/K", "/K", "/k", "/中文", "/I", "/İ", "/ı", "/i", "/\xff", "/\uFFFD"}
	for _, a := range paths {
		for _, b := range paths {
			if (foldMetaPath(a) == foldMetaPath(b)) != strings.EqualFold(a, b) {
				t.Fatalf("incorrect case folding for %q and %q", a, b)
			}
		}
	}
}

func TestNearestMetaPreload(t *testing.T) {
	const parent = "/test-meta-preload"
	for _, path := range []string{parent, parent + "/Exact", parent + "/EXACT", parent + "/Σ"} {
		m := &model.Meta{Path: path, ReadUsers: []uint{42}, ReadUsersSub: true}
		if err := CreateMeta(m); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := DeleteMetaById(m.ID); err != nil {
				t.Error(err)
			}
		})
	}
	var queries atomic.Int64
	const hook = "test:count_meta_preload"
	q := db.GetDb().Callback().Query()
	if err := q.After("gorm:query").Register(hook, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Model.(*model.Meta); ok {
			queries.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { q.Remove(hook) })
	paths := []string{parent + "/Exact", parent + "/EXACT", parent + "/exact", parent + "/ς"}
	for i := range 300 {
		paths = append(paths, fmt.Sprintf("%s/%d", parent, i))
	}
	PrefetchMetas(paths)
	for i, p := range paths {
		m, err := GetMetaByPath(p)
		if i < 2 {
			if err != nil || m.Path != p || !m.ReadUsersSub || len(m.ReadUsers) != 1 || m.ReadUsers[0] != 42 {
				t.Fatalf("exact %q: %+v, %v", p, m, err)
			}
		} else if !errors.Is(err, errs.MetaNotFound) {
			t.Fatalf("expected miss on %q, got %+v, %v", p, m, err)
		}
	}
	if got := queries.Load(); got != 2 {
		t.Fatalf("expected two batches, got %d queries", got)
	}
	for _, tc := range []struct{ request, want string }{
		{"/Exact", "/Exact"}, {"/EXACT", "/EXACT"}, {"/ς", "/Σ"}, {"/19", ""},
	} {
		m, err := GetNearestMeta(parent + tc.request)
		if err != nil || m.Path != parent+tc.want {
			t.Fatalf("nearest %q: %+v, %v", tc.request, m, err)
		}
	}
	if _, err := GetNearestMeta(parent + "/exact"); err == nil || !strings.Contains(err.Error(), "multiple metas") {
		t.Fatalf("expected ambiguous match, got %v", err)
	}
	before := queries.Load()
	PrefetchMetas(paths)
	if queries.Load() != before {
		t.Fatal("repeated prefetch queried cached entries")
	}
}

func TestNearestMetaInvalidation(t *testing.T) {
	const old, renamed = "/meta-invalidation-old", "/meta-invalidation-new"
	PrefetchMetas([]string{old, renamed})
	assert := func(path, want string) {
		t.Helper()
		m, err := GetNearestMeta(path)
		if want == "" && errors.Is(err, errs.MetaNotFound) {
			return
		}
		if err != nil || m == nil || m.Path != want {
			t.Fatalf("%q expected %q, got %+v, %v", path, want, m, err)
		}
	}
	assert(old, "")
	m := &model.Meta{Path: old}
	if err := CreateMeta(m); err != nil {
		t.Fatal(err)
	}
	assert(old, old)
	assert(strings.ToUpper(old), old)
	m.Path = renamed
	if err := UpdateMeta(m); err != nil {
		t.Fatal(err)
	}
	assert(old, "")
	assert(strings.ToUpper(old), "")
	assert(renamed, renamed)
	if err := DeleteMetaById(m.ID); err != nil {
		t.Fatal(err)
	}
	assert(renamed, "")
}

func TestMetaPreloadErrorFallsBackToExactLookup(t *testing.T) {
	const hook = "test:fail_meta_lookup"
	queryError := errors.New("meta database failure")
	q := db.GetDb().Callback().Query()
	if err := q.Before("gorm:query").Register(hook, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Model.(*model.Meta); ok {
			tx.AddError(queryError)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { q.Remove(hook) })
	paths := []string{"/preload-error-1", "/preload-error-2"}
	PrefetchMetas(paths)
	for _, p := range paths {
		if _, err := GetNearestMeta(p); !errors.Is(err, queryError) {
			t.Fatalf("%q error = %v, want database error", p, err)
		}
	}
}

func BenchmarkGetNearestMeta(b *testing.B) {
	m := &model.Meta{Path: "/benchmark-Σ"}
	if err := CreateMeta(m); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := DeleteMetaById(m.ID); err != nil {
			b.Error(err)
		}
	})
	for _, p := range []string{m.Path, "/benchmark-ς", "/benchmark-Σ/child"} {
		b.Run(p, func(b *testing.B) {
			if _, err := GetNearestMeta(p); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := GetNearestMeta(p); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
