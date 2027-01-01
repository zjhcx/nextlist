//go:build sqlite_cgo_compat || (linux && (mips || mips64 || mips64le || mipsle || loong64)) || (windows && 386)

package bootstrap

import (
	"fmt"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func openSQLite(dsn string) gorm.Dialector {
	t := computeSQLiteTuning(dsn)
	params := fmt.Sprintf(
		"_journal=WAL&_vacuum=incremental&_busy_timeout=10000&_synchronous=NORMAL&_cache_size=-%d&_txlock=immediate",
		t.CacheSizeKiB,
	)
	return sqlite.Open(appendDSNParams(dsn, params))
}
