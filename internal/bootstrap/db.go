package bootstrap

import (
	"fmt"
	stdlog "log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/cmd/flags"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/shirou/gopsutil/v4/disk"
	log "github.com/sirupsen/logrus"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

type sqliteTuning struct {
	InMemory         bool
	MaxOpenConns     int
	MaxIdleConns     int
	ConnMaxIdleTime  time.Duration
	CacheSizeKiB     int
	JournalSizeLimit int64
	TempStoreMemory  bool
}

func sqliteDSNFilePath(dsn string) string {
	raw := dsn
	if idx := strings.IndexByte(raw, '?'); idx >= 0 {
		raw = raw[:idx]
	}
	raw = strings.TrimPrefix(raw, "file:")
	if raw == "" || raw == ":memory:" {
		return ""
	}
	return raw
}

func sqliteWorkingSetBytes(dbFile string) uint64 {
	if dbFile == "" {
		return 0
	}
	var total uint64
	for _, p := range []string{dbFile, dbFile + "-wal"} {
		if st, err := os.Stat(p); err == nil && st.Size() > 0 {
			total += uint64(st.Size())
		}
	}
	return total
}

func computeSQLiteTuning(dsn string) sqliteTuning {
	p := conf.ActiveRuntimeProfile()
	pageSize := max(4096, p.PageSize)
	inMemory := strings.Contains(dsn, ":memory:") || strings.Contains(dsn, "mode=memory")
	dbFile := sqliteDSNFilePath(dsn)

	maxOpen := 1
	maxIdle := 1
	if !inMemory {
		memCap := p.CPUCores * 2
		if p.EffectiveMemory > 0 {
			memCap = max(1, int(p.EffectiveMemory/(uint64(pageSize)*16384)))
		}
		maxOpen = max(1, min(p.CPUCores*2, memCap))
		maxIdle = max(1, (maxOpen+1)/2)
	}

	pagerBudget := uint64(pageSize) * 512
	if p.EffectiveMemory > 0 {
		maxRamPager := max(uint64(pageSize)*128, p.EffectiveMemory/64)
		baselinePager := max(uint64(pageSize)*256, p.EffectiveMemory/512)
		workingSet := max(baselinePager, sqliteWorkingSetBytes(dbFile)*2)
		pagerBudget = min(maxRamPager, workingSet)
	}
	cacheSizeKiB := max(pageSize*64/1024, int(pagerBudget/uint64(maxOpen)/1024))

	var journalLimit int64
	if !inMemory {
		var freeDisk uint64
		if dbFile != "" {
			if usage, err := disk.Usage(filepath.Dir(dbFile)); err == nil && usage != nil {
				freeDisk = usage.Free
			}
		}
		ramCap := p.EffectiveMemory / 8
		diskCap := freeDisk / 64
		var bound uint64
		switch {
		case ramCap > 0 && diskCap > 0:
			bound = min(ramCap, diskCap)
		case ramCap > 0:
			bound = ramCap
		case diskCap > 0:
			bound = diskCap
		default:
			bound = uint64(pageSize) * 1024
		}
		aligned := max(uint64(pageSize)*64, (bound/uint64(pageSize))*uint64(pageSize))
		if aligned > uint64(math.MaxInt64/2) {
			aligned = uint64(math.MaxInt64 / 2)
		}
		journalLimit = int64(aligned)
	}

	tempStoreMem := inMemory || p.AvailableMemory == 0 ||
		p.AvailableMemory > uint64(cacheSizeKiB)*1024*uint64(maxOpen)*4

	return sqliteTuning{
		InMemory:         inMemory,
		MaxOpenConns:     maxOpen,
		MaxIdleConns:     maxIdle,
		ConnMaxIdleTime:  p.IdleResourceTTL,
		CacheSizeKiB:     cacheSizeKiB,
		JournalSizeLimit: journalLimit,
		TempStoreMemory:  tempStoreMem,
	}
}

func InitDB() {
	logLevel := logger.Silent
	if flags.Debug || flags.Dev {
		logLevel = logger.Info
	}
	newLogger := logger.New(
		stdlog.New(log.StandardLogger().Out, "\r\n", stdlog.LstdFlags),
		logger.Config{
			SlowThreshold:             time.Second,
			LogLevel:                  logLevel,
			IgnoreRecordNotFoundError: true,
			Colorful:                  true,
		},
	)
	gormConfig := &gorm.Config{
		NamingStrategy: schema.NamingStrategy{
			TablePrefix: conf.Conf.Database.TablePrefix,
		},
		Logger: newLogger,
	}
	var dB *gorm.DB
	var err error
	var sqliteDSN string
	if flags.Dev {
		sqliteDSN = "file::memory:?cache=shared"
		dB, err = gorm.Open(openSQLite(sqliteDSN), gormConfig)
		conf.Conf.Database.Type = "sqlite3"
	} else {
		database := conf.Conf.Database
		switch database.Type {
		case "sqlite3":
			{
				if !(strings.HasSuffix(database.DBFile, ".db") && len(database.DBFile) > 3) {
					log.Fatalf("db name error.")
				}
				sqliteDSN = database.DBFile
				dB, err = gorm.Open(openSQLite(sqliteDSN), gormConfig)
			}
		case "mysql":
			{
				dsn := database.DSN
				if dsn == "" {
					//[username[:password]@][protocol[(address)]]/dbname[?param1=value1&...&paramN=valueN]
					dsn = fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?charset=utf8mb4&parseTime=True&loc=Local&tls=%s",
						database.User, database.Password, database.Host, database.Port, database.Name, database.SSLMode)
				}
				dB, err = gorm.Open(mysql.Open(dsn), gormConfig)
			}
		case "postgres":
			{
				dsn := database.DSN
				if dsn == "" {
					if database.Password != "" {
						dsn = fmt.Sprintf("host=%s user=%s password=%s dbname=%s port=%d sslmode=%s TimeZone=Asia/Shanghai",
							database.Host, database.User, database.Password, database.Name, database.Port, database.SSLMode)
					} else {
						dsn = fmt.Sprintf("host=%s user=%s dbname=%s port=%d sslmode=%s TimeZone=Asia/Shanghai",
							database.Host, database.User, database.Name, database.Port, database.SSLMode)
					}
				}
				dB, err = gorm.Open(postgres.Open(dsn), gormConfig)
			}
		default:
			log.Fatalf("not supported database type: %s", database.Type)
		}
	}
	if err != nil {
		log.Fatalf("failed to connect database:%s", err.Error())
	}
	if conf.Conf.Database.Type == "sqlite3" {
		if err := configureSQLiteDB(dB, sqliteDSN); err != nil {
			log.WithError(err).Warn("failed to apply SQLite tuning")
		}
	} else if sqlDB, err := dB.DB(); err == nil {
		p := conf.ActiveRuntimeProfile()
		if p.DBMaxOpenConns > 0 {
			sqlDB.SetMaxOpenConns(p.DBMaxOpenConns)
		}
		if p.DBMaxIdleConns > 0 {
			sqlDB.SetMaxIdleConns(p.DBMaxIdleConns)
		}
		if p.IdleResourceTTL > 0 {
			sqlDB.SetConnMaxIdleTime(p.IdleResourceTTL)
		}
	}
	db.Init(dB)
}

func configureSQLiteDB(dB *gorm.DB, dsn string) error {
	t := computeSQLiteTuning(dsn)
	if !t.InMemory && t.JournalSizeLimit > 0 {
		if err := dB.Exec(fmt.Sprintf("PRAGMA journal_size_limit = %d;", t.JournalSizeLimit)).Error; err != nil {
			return err
		}
	}
	tempStore := "FILE"
	if t.TempStoreMemory {
		tempStore = "MEMORY"
	}
	if err := dB.Exec("PRAGMA temp_store = " + tempStore + ";").Error; err != nil {
		return err
	}
	sqlDB, err := dB.DB()
	if err != nil {
		return err
	}
	sqlDB.SetMaxOpenConns(t.MaxOpenConns)
	sqlDB.SetMaxIdleConns(t.MaxIdleConns)
	if !t.InMemory && t.ConnMaxIdleTime > 0 {
		sqlDB.SetConnMaxIdleTime(t.ConnMaxIdleTime)
	}
	return nil
}

// appendDSNParams appends SQLite DSN query parameters while keeping the ones
// already present. The accepted pragma syntax differs between the pure-Go and
// the cgo builds, so each build supplies its own parameter list.
func appendDSNParams(dsn, params string) string {
	if params == "" {
		return dsn
	}
	switch {
	case strings.HasSuffix(dsn, "?"), strings.HasSuffix(dsn, "&"):
		return dsn + params
	case strings.Contains(dsn, "?"):
		return dsn + "&" + params
	default:
		return dsn + "?" + params
	}
}
