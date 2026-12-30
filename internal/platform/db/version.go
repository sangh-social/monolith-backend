package db

import (
	"context"
	"fmt"
	"io/fs"

	"github.com/pressly/goose/v3"

	"github.com/sangh-social/monolith-backend/migrations"
)

// SchemaVersion returns the number of the newest migration that has run in the
// database, or 0 if none has.
func (d *DB) SchemaVersion(ctx context.Context) (int64, error) {
	var version int64
	err := d.QueryRow(ctx, "SELECT coalesce(max(version_id), 0) FROM public.goose_db_version").Scan(&version)
	if sqlState(err) == codeUndefinedTable {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return version, nil
}

// BuildVersion returns the number of the newest migration built into the program.
func BuildVersion() (int64, error) {
	files, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		return 0, fmt.Errorf("list migrations: %w", err)
	}
	var newest int64
	for _, file := range files {
		version, err := goose.NumericComponent(file)
		if err != nil {
			return 0, fmt.Errorf("migration %s: %w", file, err)
		}
		newest = max(newest, version)
	}
	return newest, nil
}
