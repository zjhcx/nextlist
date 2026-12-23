package db

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"sync"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The automatic index update compares names only. Cache a proof that the
// listing matched the persisted names, never file objects or access decisions.
type searchDirectory struct {
	Parent string `gorm:"primaryKey"`
	Digest []byte
}

// SearchIndexCache is shared by the two SQL index modes. Initialize lazily so
// installations without automatic indexing don't pay for cache maintenance.
type SearchIndexCache struct {
	once    sync.Once
	enabled bool
}

func initSearchCache(d *gorm.DB) error {
	return d.Transaction(func(tx *gorm.DB) error {
		if err := tx.AutoMigrate(&searchDirectory{}); err != nil {
			return err
		}
		stmt := &gorm.Statement{DB: tx}
		if err := stmt.Parse(&model.SearchNode{}); err != nil {
			return err
		}
		nodes := stmt.Schema.Table
		if err := stmt.Parse(&searchDirectory{}); err != nil {
			return err
		}
		dirs := stmt.Schema.Table
		// Invalidate in the same transaction as every writer, including bulk
		// imports, subtree deletes and changes from another OpenList process.
		for _, event := range []struct{ op, where string }{
			{"INSERT", "parent = NEW.parent"},
			{"DELETE", "parent = OLD.parent"},
			{"UPDATE", "parent IN (OLD.parent, NEW.parent)"},
		} {
			name := dirs + "_" + event.op
			var count int
			if err := tx.Raw("SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name=? AND tbl_name=?", name, nodes).Scan(&count).Error; err != nil {
				return err
			}
			if count != 0 {
				continue
			}
			// A table rebuild can drop its triggers without dropping our rows.
			if err := tx.Where("1=1").Delete(&searchDirectory{}).Error; err != nil {
				return err
			}
			sql := fmt.Sprintf("CREATE TRIGGER %s AFTER %s ON %s BEGIN DELETE FROM %s WHERE %s; END", stmt.Quote(name), event.op, stmt.Quote(nodes), stmt.Quote(dirs), event.where)
			if err := tx.Exec(sql).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// IndexedNames returns the prior names for a diff, or a verified cache hit.
// A different listing order merely causes a miss. Length prefixes distinguish
// even names containing arbitrary separator bytes.
func (c *SearchIndexCache) IndexedNames(ctx context.Context, parent string, objs []model.Obj) ([]string, bool, error) {
	d := db.WithContext(ctx)
	var names []string
	load := func(tx *gorm.DB) error {
		return tx.Model(&model.SearchNode{}).Where("parent = ?", parent).Pluck("name", &names).Error
	}
	fallback := func() ([]string, bool, error) {
		names = nil
		err := load(d)
		return names, false, err
	}
	if c == nil || len(objs) < 256 || d.Dialector.Name() != "sqlite" {
		return fallback()
	}
	c.once.Do(func() {
		if err := initSearchCache(db); err != nil {
			log.Warnf("index directory cache disabled: %v", err)
			return
		}
		c.enabled = true
	})
	if !c.enabled {
		return fallback()
	}
	h := sha256.New()
	var size [8]byte
	for _, obj := range objs {
		name := obj.GetName()
		binary.LittleEndian.PutUint64(size[:], uint64(len(name)))
		h.Write(size[:])
		h.Write([]byte(name))
	}
	key := searchDirectory{Parent: parent, Digest: h.Sum(nil)}
	var count int64
	if err := d.Model(&searchDirectory{}).Where("parent = ? AND digest = ?", parent, key.Digest).Count(&count).Error; err != nil {
		return fallback()
	}
	if count == 1 {
		return nil, true, nil
	}
	// Do not publish a digest computed before a concurrent index change.
	matched := false
	err := d.Transaction(func(tx *gorm.DB) error {
		if err := load(tx); err != nil {
			return err
		}
		if len(names) != len(objs) {
			return nil
		}
		seen := make(map[string]int, len(names))
		for _, name := range names {
			seen[name]++
		}
		for _, obj := range objs {
			name := obj.GetName()
			if seen[name] == 0 {
				return nil
			}
			seen[name]--
		}
		matched = true
		return tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&key).Error
	})
	if err != nil {
		// A busy DB or failed cache write must not block a normal index diff.
		return fallback()
	}
	return names, matched, nil
}
