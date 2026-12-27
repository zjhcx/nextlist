package local

// TestDirCalculateSize tests the directory size calculation
// It should be run with the local driver enabled and directory size calculation set to true
import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
)

func generatedTestDir(dir string, dep, filecount int) {
	if dep == 0 {
		return
	}
	for i := 0; i < dep; i++ {
		subDir := dir + "/dir" + strconv.Itoa(i)
		os.Mkdir(subDir, 0755)
		generatedTestDir(subDir, dep-1, filecount)
		generatedFiles(subDir, filecount)
	}
}

func generatedFiles(path string, count int) error {
	for i := 0; i < count; i++ {
		filePath := filepath.Join(path, "file"+strconv.Itoa(i)+".txt")
		file, err := os.Create(filePath)
		if err != nil {
			return err
		}
		// 使用随机ascii字符填充文件
		content := make([]byte, 1024) // 1KB file
		for j := range content {
			content[j] = byte('a' + j%26) // Fill with 'a' to 'z'
		}
		_, err = file.Write(content)
		if err != nil {
			return err
		}
		file.Close()
	}
	return nil
}

func TestDirectorySizeBatchesAndChanges(t *testing.T) {
	root := t.TempDir()
	const count = 513
	if err := generatedFiles(root, count); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(root, "old")
	nested := filepath.Join(old, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := generatedFiles(nested, 2); err != nil {
		t.Fatal(err)
	}
	m := DirectoryMap{root: root}
	if got, err := m.CalculateDirSize(root); err != nil || got != (count+2)*1024 {
		t.Fatalf("initial size = %d, %v", got, err)
	}
	if err := os.RemoveAll(old); err != nil {
		t.Fatal(err)
	}
	added := filepath.Join(root, "added")
	if err := os.Mkdir(added, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := generatedFiles(added, 1); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got, err := m.UpdateDirSize(root); err != nil || got != (count+1)*1024 {
			t.Fatalf("updated size = %d, %v", got, err)
		}
		if m.Has(old) || m.Has(nested) || !m.Has(added) {
			t.Fatal("cached subtree does not match directory contents")
		}
	}
}

func BenchmarkUpdateDirSize(b *testing.B) {
	for _, kind := range []string{"files", "dirs"} {
		b.Run(kind, func(b *testing.B) {
			root := b.TempDir()
			const n = 2048
			if kind == "files" {
				if err := generatedFiles(root, n); err != nil {
					b.Fatal(err)
				}
			} else {
				for i := range n {
					if err := os.Mkdir(filepath.Join(root, strconv.Itoa(i)), 0o755); err != nil {
						b.Fatal(err)
					}
				}
			}
			m := DirectoryMap{root: root}
			want, err := m.CalculateDirSize(root)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if got, err := m.UpdateDirSize(root); err != nil || got != want {
					b.Fatal(got, err)
				}
			}
		})
	}
}

// performance tests for directory size calculation
func BenchmarkCalculateDirSize(t *testing.B) {
	// 初始化t的日志
	t.Logf("Starting performance test for directory size calculation")
	// 确保测试目录存在
	if testing.Short() {
		t.Skip("Skipping performance test in short mode")
	}
	// 创建tmp directory for testing
	testTempDir := t.TempDir()
	err := os.MkdirAll(testTempDir, 0755)
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testTempDir) // Clean up after test
	// 构建一个深度为5，每层10个文件和10个目录的目录结构
	generatedTestDir(testTempDir, 5, 10)
	// Initialize the local driver with directory size calculation enabled
	d := &Local{
		directoryMap: DirectoryMap{
			root: testTempDir,
		},
		Addition: Addition{
			DirectorySize: true,
			RootPath: driver.RootPath{
				RootFolderPath: testTempDir,
			},
		},
	}
	//record the start time
	t.StartTimer()
	// Calculate the directory size
	err = d.directoryMap.RecalculateDirSize()
	if err != nil {
		t.Fatalf("Failed to calculate directory size: %v", err)
	}
	//record the end time
	t.StopTimer()
	// Print the size and duration
	node, ok := d.directoryMap.Get(d.directoryMap.root)
	if !ok {
		t.Fatalf("Failed to get root node from directory map")
	}
	t.Logf("Directory size: %d bytes", node.fileSum+node.directorySum)
	t.Logf("Performance test completed successfully")
}
