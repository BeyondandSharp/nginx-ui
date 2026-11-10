package legacy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/0xJacky/Nginx-UI/settings"
	cSettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// OpenDatabase opens an existing controller SQLite database read-only. It never
// creates, migrates or changes the file. The caller owns the returned handle and
// should close its underlying *sql.DB.
func OpenDatabase(path string) (*gorm.DB, error) {
	if path == "" {
		return nil, errors.New("legacy export: database path is required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("legacy export: resolve database path: %w", err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return nil, fmt.Errorf("legacy export: inspect database: %w", err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("legacy export: %s is a directory, not a database", absolute)
	}
	dsn := "file:" + filepath.ToSlash(absolute) + "?mode=ro"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger:                 logger.Default.LogMode(logger.Silent),
		SkipDefaultTransaction: true,
	})
	if err != nil {
		return nil, fmt.Errorf("legacy export: open %s read-only: %w", absolute, err)
	}
	return db, nil
}

// DatabasePathForConfig runs the same settings bootstrap as the cert CLI and
// returns the controller database path derived from the configuration file:
// <directory of app.ini>/<database name>.db.
func DatabasePathForConfig(configPath string) (string, error) {
	if configPath == "" {
		return "", errors.New("legacy export: configuration path is required")
	}
	if _, err := os.Stat(configPath); err != nil {
		return "", fmt.Errorf("legacy export: inspect configuration: %w", err)
	}
	settings.Init(configPath)
	confPath := cSettings.ConfPath
	if confPath == "" {
		return "", errors.New("legacy export: the configuration bootstrap did not set a configuration path")
	}
	name := settings.DatabaseSettings.GetName()
	if name == "" {
		name = "database"
	}
	return filepath.Join(filepath.Dir(confPath), name+".db"), nil
}

// OpenConfigDatabase runs DatabasePathForConfig and opens the configured
// controller database read-only. It is the --config entry point.
func OpenConfigDatabase(configPath string) (*gorm.DB, string, error) {
	databasePath, err := DatabasePathForConfig(configPath)
	if err != nil {
		return nil, "", err
	}
	db, err := OpenDatabase(databasePath)
	if err != nil {
		return nil, databasePath, err
	}
	return db, databasePath, nil
}

// Close closes the SQL pool of a GORM handle.
func Close(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}
