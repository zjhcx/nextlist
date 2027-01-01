package op

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func TestVirtualMountDetails(t *testing.T) {
	const prefix = "/virtual-mount-test"
	mount := func(suffix string, order int, total int64) *detailsDriver {
		d := newDetailsDriver(t, total)
		storagesMap.Delete(d.MountPath)
		d.MountPath = prefix + suffix
		d.Order = order
		d.Modified = time.Unix(total, 0)
		storagesMap.Store(d.MountPath, d)
		return d
	}
	mount("", 0, 10)
	mount("-sibling/hidden", 0, 20)
	nested := mount("/z/nested", 0, 30)
	mount("/a/only", 1, 40)
	b := mount("/b", 1, 50)
	z := mount("/z", 2, 60)
	balanced := mount("/z.balance", 2, 70)

	files := GetStorageVirtualFilesWithDetailsByPath(context.Background(), prefix, false, false, "")
	if len(files) != 3 || files[0].GetName() != "z" || files[1].GetName() != "a" || files[2].GetName() != "b" {
		t.Fatalf("expected z, a, b in mount order, got %+v", files)
	}
	if !files[0].ModTime().Equal(nested.Modified) || model.GetObjMask(files[0]) != model.Locked|model.Virtual {
		t.Fatalf("direct mount must upgrade the nested entry without changing its timestamp: %+v", files[0])
	}
	if model.GetObjMask(files[1]) != model.ReadOnly|model.Virtual {
		t.Fatal("nested-only entry must be read-only")
	}
	for i, want := range []int64{60, 0, 50} {
		details, ok := model.GetStorageDetails(files[i])
		if want == 0 && ok || want != 0 && (!ok || details == nil || details.TotalSpace != want) {
			t.Fatalf("%s details = %+v, want total %d", files[i].GetName(), details, want)
		}
	}
	z.setTotal(80)
	filtered := GetStorageVirtualFilesWithDetailsByPath(context.Background(), prefix+"/", false, true, "z")
	if len(filtered) != 1 || filtered[0].GetName() != "z" {
		t.Fatalf("unexpected filtered listing: %+v", filtered)
	}
	if details, _ := model.GetStorageDetails(filtered[0]); details == nil || details.TotalSpace != 80 {
		t.Fatalf("refresh returned stale details: %+v", details)
	}
	if z.calls.Load() != 2 || b.calls.Load() != 1 || nested.calls.Load() != 0 || balanced.calls.Load() != 0 {
		t.Fatal("expected one probe per listed direct mount, including the first of the balanced mounts")
	}
	if missing := GetStorageVirtualFilesByPath(prefix + "/empty"); missing == nil || len(missing) != 0 {
		t.Fatalf("empty listing must be a non-nil empty slice: %#v", missing)
	}
}

func BenchmarkStorageVirtualFiles(b *testing.B) {
	for _, count := range []int{10, 100, 1000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			const prefix = "/virtual-mount-bench"
			for i := range count {
				mount := fmt.Sprintf("%s/%d", prefix, i)
				storagesMap.Store(mount, &detailsDriver{Storage: model.Storage{MountPath: mount}})
				b.Cleanup(func() { storagesMap.Delete(mount) })
			}
			for _, tc := range []struct{ name, filter string }{{"all", ""}, {"single", "0"}, {"miss", "missing"}} {
				b.Run(tc.name, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						getStorageVirtualFilesByPath(prefix, nil, tc.filter)
					}
				})
			}
		})
	}
}

func BenchmarkGetBalancedStorage(b *testing.B) {
	for _, count := range []int{10, 100, 1000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			const prefix = "/routing-bench"
			for i := range count {
				mount := fmt.Sprintf("%s/m%d", prefix, i)
				storagesMap.Store(mount, &detailsDriver{Storage: model.Storage{MountPath: mount}})
				b.Cleanup(func() { storagesMap.Delete(mount) })
			}
			target := fmt.Sprintf("%s/m%d/a/b/c/file.mp4", prefix, count/2)
			if GetBalancedStorage(target) == nil {
				b.Fatal("expected matched storage")
			}
			b.ReportAllocs()
			for b.Loop() {
				if GetBalancedStorage(target) == nil {
					b.Fatal("expected matched storage")
				}
			}
		})
	}
}
