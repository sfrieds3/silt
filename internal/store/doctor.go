package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"syscall"
)

// CheckSchemaVersion verifies the cache schema without creating or migrating it.
func (s *Store) CheckSchemaVersion(ctx context.Context) (string, error) {
	var version string
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='schema_version'`).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("schema_version is missing (expected %d)", schemaVersion)
	}
	if err != nil {
		return "", err
	}
	if version != fmt.Sprint(schemaVersion) {
		return "", fmt.Errorf("schema version %q, expected %d", version, schemaVersion)
	}
	return version, nil
}

// CheckFTS verifies the inverted index against events. FTS5 exposes the check as an
// INSERT, so it needs a write-capable connection even though the check doesn't change
// the index. Never create or migrate the database, wait for a writer, or commit.
func (s *Store) CheckFTS(ctx context.Context) error {
	db, err := sql.Open("sqlite", sqliteURI(s.Path)+"?mode=rw&_pragma=busy_timeout(0)")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var one int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM pragma_table_list('events_fts') WHERE schema='main' AND type='virtual'`).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("events_fts is missing or is not a virtual table")
	}
	if err != nil {
		return err
	}
	// With rank=1, FTS5 also checks that it agrees with its external content table.
	_, checkErr := tx.ExecContext(ctx, `INSERT INTO events_fts(events_fts, rank) VALUES('integrity-check', 1)`)
	rollbackErr := tx.Rollback()
	if checkErr != nil {
		return checkErr
	}
	return rollbackErr
}

// CheckLock checks for an active writer without waiting or creating a lock file.
// A leftover, unlocked file is normal. This is a snapshot, not a lock held by doctor.
func CheckLock(indexPath string) error {
	f, err := os.OpenFile(indexPath+".lock", os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", f.Name())
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return ErrLocked
	}
	return err
}
