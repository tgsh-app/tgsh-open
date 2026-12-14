// Package inventorydb stores dialog and custom folder observations in local SQLite.
package inventorydb

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	applicationID       = 0x5447494E // TGIN
	dialogSchemaVersion = 2
	folderSchemaVersion = 3
	// schemaVersion remains the dialog membership threshold used by existing readers.
	schemaVersion              = 4
	folderHistorySchemaVersion = 5
)

// On Unix, closing a raw file descriptor can release SQLite locks held by this
// process on the same file. Read the recovery header with no connections open.
var sqliteFiles sync.RWMutex

const schema = `
CREATE TABLE profiles (
    profile TEXT PRIMARY KEY NOT NULL,
    owner_user_id TEXT UNIQUE NOT NULL
) STRICT;

CREATE TABLE observations (
    profile TEXT NOT NULL REFERENCES profiles(profile),
    finished_key TEXT NOT NULL,
    digest BLOB NOT NULL,
    complete INTEGER NOT NULL,
    summary_json TEXT NOT NULL,
    PRIMARY KEY (profile, finished_key)
) STRICT;

CREATE INDEX observations_complete ON observations(profile, finished_key) WHERE complete = 1;

CREATE TABLE known_dialogs (
    profile TEXT NOT NULL,
    finished_key TEXT NOT NULL,
    peer_type TEXT NOT NULL,
    peer_id TEXT NOT NULL,
    folder TEXT NOT NULL,
    kind TEXT NOT NULL,
    title TEXT,
    username TEXT,
    unread TEXT,
    pinned INTEGER,
    muted INTEGER,
    forbidden INTEGER,
    PRIMARY KEY (profile, peer_type, peer_id),
    FOREIGN KEY (profile, finished_key) REFERENCES observations(profile, finished_key)
) STRICT;

CREATE INDEX known_dialogs_by_snapshot ON known_dialogs(profile, finished_key);

CREATE VIEW dialogs AS
SELECT d.* FROM profiles AS p JOIN known_dialogs AS d
ON d.profile = p.profile AND d.finished_key = (
    SELECT max(o.finished_key) FROM observations AS o
    WHERE o.profile = p.profile AND o.complete = 1
);
`

func open(path string, write bool) (*sql.DB, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular database file", path)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uriPath := filepath.ToSlash(absolute)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	query := url.Values{
		"mode":    {"ro"},
		"_pragma": {"busy_timeout(5000)", "foreign_keys(ON)", "trusted_schema(OFF)"},
	}
	if write {
		query.Set("mode", "rw")
		query.Set("_txlock", "immediate")
	}
	uri := url.URL{Scheme: "file", Path: uriPath, RawQuery: query.Encode()}
	return sql.Open("sqlite", uri.String())
}

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func checkSchema(ctx context.Context, db queryRower) error {
	_, err := readSchemaVersion(ctx, db)
	return err
}

func readSchemaVersion(ctx context.Context, db queryRower) (int32, error) {
	var app, version int32
	err := db.QueryRowContext(ctx,
		"SELECT application_id, user_version FROM pragma_application_id(), pragma_user_version()").
		Scan(&app, &version)
	if err != nil {
		return 0, fmt.Errorf("read SQLite schema version: %w", err)
	}
	return version, checkIdentity(app, version)
}

func checkIdentity(app, version int32) error {
	if app != applicationID {
		return errors.New("SQLite file does not belong to tgsh-open inventory")
	}
	if version < dialogSchemaVersion || version > folderHistorySchemaVersion {
		return fmt.Errorf("unsupported tgsh-open database schema version %d", version)
	}
	return nil
}

// Inspect the schema in read-only mode before taking a write lock.
func inspect(ctx context.Context, path string) error {
	sqliteFiles.RLock()
	defer sqliteFiles.RUnlock()
	db, err := open(path, false)
	if err != nil {
		return err
	}
	defer db.Close()
	return checkSchema(ctx, db)
}

// Read the page-one header without entering SQLite's recovery path.
func checkRecoveryHeader(path string) error {
	sqliteFiles.Lock()
	defer sqliteFiles.Unlock()
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	// See https://www.sqlite.org/fileformat2.html#the_database_header.
	var header [100]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return err
	}
	if string(header[:16]) != "SQLite format 3\x00" || header[18] != 1 || header[19] != 1 {
		return errors.New("invalid SQLite rollback-mode header")
	}
	version := int32(binary.BigEndian.Uint32(header[60:64]))
	app := int32(binary.BigEndian.Uint32(header[68:72]))
	return checkIdentity(app, version)
}

// Build a new database privately and publish it only if the path is still free.
// The loser of a concurrent creation can then import into the winner's database.
func create(ctx context.Context, path string, write func(*sql.Tx) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tgsh-open-*.sqlite")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := writeTransaction(ctx, f.Name(), true, write); err != nil {
		return err
	}
	return os.Link(f.Name(), path)
}

func writeTransaction(ctx context.Context, path string, initialize bool, write func(*sql.Tx) error) error {
	sqliteFiles.RLock()
	defer sqliteFiles.RUnlock()
	db, err := open(path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if initialize {
		pragmas := fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = %d;", applicationID, folderHistorySchemaVersion)
		if _, err := tx.ExecContext(ctx, schema+folderHistorySchema+membershipSchema+pragmas); err != nil {
			return err
		}
	} else {
		version, err := readSchemaVersion(ctx, tx)
		if err != nil {
			return err
		}
		if version < schemaVersion {
			if err := migrateMembership(ctx, tx); err != nil {
				return err
			}
		}
		if err := migrateFolderHistory(ctx, tx); err != nil {
			return err
		}
	}
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func validateTarget(path, profile string) error {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(profile) == "" {
		return errors.New("--db and --profile require non-empty values")
	}
	return nil
}

func writeInventory(ctx context.Context, path string, allowCreate bool, write func(*sql.Tx) error) error {
	err := inspect(ctx, path)
	if errors.Is(err, fs.ErrNotExist) {
		if !allowCreate {
			return errors.New("first import requires --bind-owner ID")
		}
		err = create(ctx, path, write)
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		err = inspect(ctx, path)
	}
	if err != nil {
		var sqliteErr *sqlite.Error
		if !errors.As(err, &sqliteErr) || sqliteErr.Code() != sqlite3.SQLITE_READONLY_ROLLBACK {
			return err
		}
		if err := checkRecoveryHeader(path); err != nil {
			return fmt.Errorf("verify database before SQLite rollback: %w", err)
		}
	}
	return writeTransaction(ctx, path, false, write)
}
