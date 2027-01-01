//go:build !sqlite_cgo_compat && !(linux && (mips || mips64 || mips64le || mipsle || loong64)) && !(windows && 386)

package bootstrap

import (
	"fmt"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func openSQLite(dsn string) gorm.Dialector {
	// glebarez/go-sqlite only understands "_pragma=" parameters; the mattn style
	// "_journal=", "_busy_timeout=" ones are silently ignored, which left the
	// database in rollback-journal mode with the driver default 5s busy timeout.
	// Both builds also set _txlock=immediate so write transactions acquire the
	// RESERVED lock upfront instead of hitting SHARED->RESERVED upgrade deadlocks.
	t := computeSQLiteTuning(dsn)
	tempStore := "FILE"
	if t.TempStoreMemory {
		tempStore = "MEMORY"
	}
	params := fmt.Sprintf(
		"_pragma=journal_mode(WAL)&_pragma=auto_vacuum(incremental)&_pragma=busy_timeout(10000)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-%d)&_pragma=temp_store(%s)",
		t.CacheSizeKiB, tempStore,
	)
	if !t.InMemory && t.JournalSizeLimit > 0 {
		params += fmt.Sprintf("&_pragma=journal_size_limit(%d)", t.JournalSizeLimit)
	}
	params += "&_txlock=immediate"
	return sqlite.Open(appendDSNParams(dsn, params))
}
