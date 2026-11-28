package gormstore

import (
	"fmt"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Open is a convenience constructor. New accepts a host-owned *gorm.DB instead.
// Migration is always explicit; close the underlying *sql.DB when finished.
func Open(driver, dsn string) (*Store, error) {
	var d gorm.Dialector
	switch driver {
	case "sqlite":
		d = sqlite.Open(dsn)
	case "mysql":
		d = mysql.Open(dsn)
	case "postgres":
		d = postgres.Open(dsn)
	default:
		return nil, fmt.Errorf("unsupported SQL driver %q", driver)
	}
	db, e := gorm.Open(d, &gorm.Config{TranslateError: true, Logger: logger.Default.LogMode(logger.Silent)})
	if e != nil {
		return nil, e
	}
	if driver == "sqlite" {
		sql, e := db.DB()
		if e != nil {
			return nil, e
		}
		sql.SetMaxOpenConns(1)
	}
	return New(db)
}
