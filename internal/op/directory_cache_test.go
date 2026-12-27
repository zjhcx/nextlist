package op

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/cache"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

func directoryObjects(n int) []model.Obj {
	objs := make([]model.Obj, n)
	for i := range objs {
		objs[i] = &model.Object{Name: strconv.Itoa(i), Size: int64(i), Modified: time.Unix(int64(i), 0)}
	}
	return objs
}

func TestDirectoryETagCompatibility(t *testing.T) {
	objs := append(directoryObjects(3), &model.Object{Name: "文\x00件", Modified: time.Now(), HashInfo: utils.NewHashInfo(utils.MD5, "test")})
	for i := range len(objs) + 1 {
		var parts []string
		for _, obj := range objs[:i] {
			parts = append(parts, obj.GetName(), obj.ModTime().UTC().Format("20060102150405"), ComputeObjETag(obj))
		}
		if got, want := ComputeDirETag(objs[:i]), cache.ComputeETag(parts...); got != want {
			t.Fatalf("%d entries: got %q, want %q", i, got, want)
		}
	}
}

func TestDirectoryCacheFirstWrite(t *testing.T) {
	d := &listErrDriver{}
	for _, remove := range []bool{false, true} {
		input := directoryObjects(2)
		dc := newDirectoryCache(input)
		first := dc.GetSortedObjects(d)
		dc.RemoveObject("missing")
		if dc.objs != nil || dc.etag != "" {
			t.Fatal("read-only listing allocated a writable copy or computed an ETag")
		}
		if got := dc.ETag(); got != ComputeDirETag(input) {
			t.Fatalf("initial ETag = %q", got)
		}
		want := input[1:]
		if remove {
			dc.RemoveObject("0")
		} else {
			replacement := &model.Object{Name: "new"}
			dc.UpdateObject("0", replacement)
			want = []model.Obj{replacement, input[1]}
		}
		if first[0].GetName() != "0" || first[1].GetName() != "1" || input[0] != first[0] {
			t.Fatal("first write changed the input or published snapshot")
		}
		if got := dc.ETag(); got != ComputeDirETag(want) {
			t.Fatalf("stale ETag after write: %q", got)
		}
		if got := dc.GetSortedObjects(d); len(got) != len(want) || got[0] != want[0] {
			t.Fatalf("unexpected listing after write: %v", got)
		}
	}
}

func TestDirectoryCacheConcurrent(t *testing.T) {
	d := &listErrDriver{}
	dc := newDirectoryCache(directoryObjects(512))
	first := dc.GetSortedObjects(d)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for range 80 {
				s := dc.snapshot(d)
				if len(s.objs) < 511 || s.lookup("0") != first[0] || dc.ETag() == "" {
					t.Error("incomplete snapshot")
				}
			}
		})
	}
	for i := range 40 {
		dc.RemoveObject("511")
		dc.UpdateObject("", &model.Object{Name: "511", Size: int64(i)})
	}
	wg.Wait()
	if first[511].GetSize() != 511 || dc.GetSortedObjects(d)[511].GetSize() != 39 {
		t.Fatal("old snapshot changed or latest update lost")
	}
}

func TestDirectoryLookupInvalidation(t *testing.T) {
	d := &listErrDriver{storage: model.Storage{MountPath: "/" + t.Name()}}
	objs := directoryObjects(300)
	first, second := objs[0], &model.Object{Name: "0", Size: -1, Modified: time.Unix(-5, 0)}
	dc := newDirectoryCache(append(objs, second))
	Cache.dirCache.Set(Key(d, "/"), dc)
	t.Cleanup(func() { Cache.DeleteDirectory(d, "/") })
	verify := func(name string, want model.Obj) {
		t.Helper()
		got, err := Get(t.Context(), d, "/"+name)
		if got != want || err != nil {
			t.Fatalf("Get %q = %v, %v", name, got, err)
		}
		if tag, ok := Cache.GetCachedObjectETag(d, "/"+name); !ok || tag != ComputeObjETag(want) {
			t.Fatalf("unexpected cached ETag %s for %q", tag, name)
		}
	}
	for range 12 {
		verify("0", first)
	}
	if dc.snapshot(d).byName == nil {
		t.Fatal("name index was not built")
	}
	dc.RemoveObject("0")
	verify("0", second)
	if ComputeObjETag(second) != `"-5--1"` {
		t.Fatal("negative hex fallback changed")
	}
	renamed := &model.Object{Name: "renamed", Size: 42}
	dc.UpdateObject("0", renamed)
	for range 12 {
		verify("renamed", renamed)
	}
	if _, ok := Cache.GetCachedObjectETag(d, "/0"); ok {
		t.Fatal("old name survived rename")
	}
}

func BenchmarkDirectoryLookup(b *testing.B) {
	for _, n := range []int{128, 256, 512, 1024, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			d := &listErrDriver{storage: model.Storage{MountPath: "/" + b.Name()}}
			objs := directoryObjects(n)
			Cache.dirCache.Set(Key(d, "/"), newDirectoryCache(objs))
			b.Cleanup(func() { Cache.DeleteDirectory(d, "/") })
			paths := make([]string, n)
			for i := range paths {
				paths[i] = "/" + objs[i].GetName()
			}
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				i = (i + 127) % n
				if got, err := Get(b.Context(), d, paths[i]); err != nil || got != objs[i] {
					b.Fatal(got, err)
				}
			}
		})
	}
}

type noCacheListDriver struct{ listErrDriver }

func (*noCacheListDriver) Config() driver.Config { return driver.Config{NoCache: true} }
func (d *noCacheListDriver) Get(context.Context, string) (model.Obj, error) {
	panic("unexpected getter")
}

type uncachedObject struct{ model.Object }

func (*uncachedObject) GetHash() utils.HashInfo { panic("unexpected directory ETag calculation") }

func TestNoCacheSkipsDirectoryETag(t *testing.T) {
	d := &noCacheListDriver{listErrDriver{files: []model.Obj{&uncachedObject{}}}}
	for _, refresh := range []bool{false, true} {
		got, err := List(t.Context(), d, "/", model.ListArgs{Refresh: refresh, SkipHook: true})
		if err != nil || len(got) != 1 || got[0] != d.files[0] {
			t.Fatalf("unexpected uncached result %v, %v", got, err)
		}
	}
}

func BenchmarkDirectoryCache(b *testing.B) {
	for _, n := range []int{100, 10000} {
		d := &noCacheListDriver{listErrDriver{files: directoryObjects(n)}}
		b.Run(fmt.Sprintf("Create/%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				dc := newDirectoryCache(d.files)
				if got := dc.GetSortedObjects(d); len(got) != n {
					b.Fatal(len(got))
				}
			}
		})
		b.Run(fmt.Sprintf("NoCache/%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := List(b.Context(), d, "/", model.ListArgs{SkipHook: true}); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("ETag/%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				ComputeDirETag(d.files)
			}
		})
	}
}
