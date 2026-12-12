package archivedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	applicationID = 0x54474152 // TGAR
	legacyVersion = 1
	schemaVersion = 3
)

const schema = `
CREATE TABLE channels (
    id INTEGER PRIMARY KEY CHECK (id > 0)
) STRICT;

CREATE TABLE channel_sources (
    channel_id INTEGER NOT NULL REFERENCES channels(id),
    source TEXT NOT NULL CHECK (source IN ('gotd', 'desktop')),
    name TEXT NOT NULL,
    date_from TEXT NOT NULL,
    date_to TEXT NOT NULL,
    timezone TEXT NOT NULL,
    PRIMARY KEY (channel_id, source, name, date_from, date_to, timezone)
) STRICT;

CREATE TABLE blobs (
    sha256 TEXT PRIMARY KEY NOT NULL,
    data BLOB NOT NULL
) STRICT;

CREATE TABLE message_observations (
    channel_id INTEGER NOT NULL REFERENCES channels(id),
    message_id INTEGER NOT NULL CHECK (message_id > 0),
    source TEXT NOT NULL CHECK (source IN ('gotd', 'desktop')),
    digest TEXT NOT NULL,
    date INTEGER NOT NULL,
    text TEXT NOT NULL,
    media TEXT NOT NULL CHECK (media IN ('', 'photo', 'document', 'webpage')),
    file_status TEXT NOT NULL CHECK (file_status IN ('', 'stored', 'omitted', 'missing')),
    file_path TEXT NOT NULL,
    original_name TEXT NOT NULL,
    mime_type TEXT NOT NULL,
    size INTEGER,
    width INTEGER,
    height INTEGER,
    sha256 TEXT REFERENCES blobs(sha256),
    CHECK ((media IN ('photo', 'document')) = (file_status <> '')),
    CHECK ((file_status = 'stored') = (sha256 IS NOT NULL)),
    PRIMARY KEY (channel_id, message_id, source DESC, digest)
) STRICT;
`

// Keep the original observation rows and their digests intact.
const mediaSchema = `
ALTER TABLE message_observations ADD COLUMN grouped_id TEXT NOT NULL DEFAULT '';
ALTER TABLE message_observations ADD COLUMN media_id TEXT NOT NULL DEFAULT '';
ALTER TABLE message_observations ADD COLUMN rendition TEXT NOT NULL DEFAULT '';
ALTER TABLE message_observations ADD COLUMN unsupported_type TEXT NOT NULL DEFAULT '';
`

func openDB(path, mode string, immutable bool) (*sql.DB, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("archive database must be a regular file")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uriPath := filepath.ToSlash(absolute)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	params := url.Values{
		"mode":    {mode},
		"_pragma": {"busy_timeout(5000)", "foreign_keys(ON)", "trusted_schema(OFF)"},
	}
	if mode == "rw" {
		params.Set("_txlock", "immediate")
	}
	if immutable {
		params.Set("immutable", "1")
	}
	uri := url.URL{Scheme: "file", Path: uriPath, RawQuery: params.Encode()}
	return sql.Open("sqlite", uri.String())
}

type schemaReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readSchemaVersion(ctx context.Context, db schemaReader) (int64, error) {
	var app, version int64
	err := db.QueryRowContext(ctx,
		"SELECT application_id, user_version FROM pragma_application_id(), pragma_user_version()").Scan(&app, &version)
	if err != nil {
		return 0, fmt.Errorf("read archive database identity: %w", err)
	}
	if app != applicationID {
		return 0, errors.New("SQLite file does not belong to tgsh-open archive")
	}
	if version < legacyVersion || version > schemaVersion {
		return 0, fmt.Errorf("unsupported tgsh-open archive schema version %d", version)
	}
	return version, nil
}

func inspect(ctx context.Context, path string, immutable bool) error {
	db, err := openDB(path, "ro", immutable)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = readSchemaVersion(ctx, db)
	return err
}

func transaction(ctx context.Context, path, mode string, initialize bool, work func(*sql.Tx) error) error {
	db, err := openDB(path, mode, false)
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
		identity := fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = %d;", applicationID, schemaVersion)
		if _, err := tx.ExecContext(ctx, schema+coverageSchema+mediaSchema+identity); err != nil {
			return err
		}
	} else {
		version, err := readSchemaVersion(ctx, tx)
		if err != nil {
			return err
		}
		if mode == "rw" && version == legacyVersion {
			if err := migrateCoverage(ctx, tx); err != nil {
				return err
			}
		}
		if mode == "rw" && version < schemaVersion {
			identity := fmt.Sprintf("PRAGMA user_version = %d;", schemaVersion)
			if _, err := tx.ExecContext(ctx, mediaSchema+identity); err != nil {
				return err
			}
		}
	}
	if err := work(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func importTransaction(ctx context.Context, path string, work func(*sql.Tx) error) error {
	err := inspect(ctx, path, false)
	if errors.Is(err, fs.ErrNotExist) {
		err = create(ctx, path, work)
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		err = inspect(ctx, path, false)
	}
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlite3.SQLITE_READONLY_ROLLBACK {
		// Read just the fixed identity before permitting SQLite to recover a
		// hot rollback journal. The identity is set before first publication.
		err = inspect(ctx, path, true)
	}
	if err != nil {
		return err
	}
	return transaction(ctx, path, "rw", false, work)
}

// Publish only a committed transaction. A concurrent creator can then use
// the winning database without replacing it.
func create(ctx context.Context, path string, work func(*sql.Tx) error) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".tgsh-archive-*.sqlite")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Close(); err != nil {
		return err
	}
	if err := transaction(ctx, file.Name(), "rw", true, work); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Link(file.Name(), path)
}
