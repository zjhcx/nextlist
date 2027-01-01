package bootstrap

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"gorm.io/gorm"
)

func TestOpenSQLiteMigratesDeleteModeToWAL(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "data.db")

	// Simulate a legacy database created in DELETE rollback journal mode.
	legacyDB, err := gorm.Open(openSQLite(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := legacyDB.Exec("PRAGMA journal_mode=DELETE; CREATE TABLE t (id INTEGER PRIMARY KEY);").Error; err != nil {
		t.Fatal(err)
	}
	sqlLegacy, err := legacyDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	_ = sqlLegacy.Close()

	expected := computeSQLiteTuning(dbPath)

	// Re-open with the standard bootstrap DSN and verify WAL + dynamic pragmas are active.
	dB, err := gorm.Open(openSQLite(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sqlDB, err := dB.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	var journalMode string
	if err := dB.Raw("PRAGMA journal_mode;").Scan(&journalMode).Error; err != nil {
		t.Fatal(err)
	}
	if strings.ToLower(journalMode) != "wal" {
		t.Fatalf("journal_mode = %q, want wal", journalMode)
	}

	var busyTimeout int
	if err := dB.Raw("PRAGMA busy_timeout;").Scan(&busyTimeout).Error; err != nil {
		t.Fatal(err)
	}
	if busyTimeout != 10000 {
		t.Fatalf("busy_timeout = %d, want 10000", busyTimeout)
	}

	if err := configureSQLiteDB(dB, dbPath); err != nil {
		t.Fatal(err)
	}
	var cacheSize int
	if err := dB.Raw("PRAGMA cache_size;").Scan(&cacheSize).Error; err != nil {
		t.Fatal(err)
	}
	if cacheSize != -expected.CacheSizeKiB {
		t.Fatalf("cache_size = %d, want -%d", cacheSize, expected.CacheSizeKiB)
	}
	var journalLimit int64
	if err := dB.Raw("PRAGMA journal_size_limit;").Scan(&journalLimit).Error; err != nil {
		t.Fatal(err)
	}
	if journalLimit != expected.JournalSizeLimit {
		t.Fatalf("journal_size_limit = %d, want %d", journalLimit, expected.JournalSizeLimit)
	}
	var tempStore int
	if err := dB.Raw("PRAGMA temp_store;").Scan(&tempStore).Error; err != nil {
		t.Fatal(err)
	}
	wantTempStore := 1
	if expected.TempStoreMemory {
		wantTempStore = 2
	}
	if tempStore != wantTempStore {
		t.Fatalf("temp_store = %d, want %d", tempStore, wantTempStore)
	}
	sqlDB, err := dB.DB()
	if err != nil {
		t.Fatal(err)
	}
	if stats := sqlDB.Stats(); stats.MaxOpenConnections != expected.MaxOpenConns {
		t.Fatalf("MaxOpenConnections = %d, want %d", stats.MaxOpenConnections, expected.MaxOpenConns)
	}
}

func TestComputeSQLiteTuningScalesWithEnvironment(t *testing.T) {
	prev := conf.GetEffectiveMemoryTotal()
	t.Cleanup(func() { conf.SetEffectiveMemoryTotal(prev) })

	dbPath := filepath.Join(t.TempDir(), "scale.db")

	conf.SetEffectiveMemoryTotal(128 << 20)
	low := computeSQLiteTuning(dbPath)

	conf.SetEffectiveMemoryTotal(2048 << 20)
	mid := computeSQLiteTuning(dbPath)

	conf.SetEffectiveMemoryTotal(16384 << 20)
	high := computeSQLiteTuning(dbPath)

	if !(low.MaxOpenConns <= mid.MaxOpenConns && mid.MaxOpenConns <= high.MaxOpenConns) {
		t.Fatalf("MaxOpenConns did not scale monotonically: low=%d mid=%d high=%d",
			low.MaxOpenConns, mid.MaxOpenConns, high.MaxOpenConns)
	}
	lowTotalPager := low.CacheSizeKiB * low.MaxOpenConns
	highTotalPager := high.CacheSizeKiB * high.MaxOpenConns
	if !(lowTotalPager < highTotalPager) {
		t.Fatalf("total SQLite pager budget did not scale with memory: low=%dKiB high=%dKiB",
			lowTotalPager, highTotalPager)
	}
	if !(low.JournalSizeLimit <= mid.JournalSizeLimit && mid.JournalSizeLimit <= high.JournalSizeLimit) {
		t.Fatalf("JournalSizeLimit did not scale monotonically: low=%d mid=%d high=%d",
			low.JournalSizeLimit, mid.JournalSizeLimit, high.JournalSizeLimit)
	}
}

func TestOpenSQLiteMemoryDSN(t *testing.T) {
	const dsn = "file::memory:?cache=shared"
	dB, err := gorm.Open(openSQLite(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sqlDB, err := dB.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := configureSQLiteDB(dB, dsn); err != nil {
		t.Fatal(err)
	}

	var probe int
	if err := dB.Raw("SELECT 1").Scan(&probe).Error; err != nil {
		t.Fatal(err)
	}
	if probe != 1 {
		t.Fatalf("probe = %d, want 1", probe)
	}
	sqlDB, err := dB.DB()
	if err != nil {
		t.Fatal(err)
	}
	if stats := sqlDB.Stats(); stats.MaxOpenConnections != 1 {
		t.Fatalf("in-memory MaxOpenConnections = %d, want 1", stats.MaxOpenConnections)
	}
}
