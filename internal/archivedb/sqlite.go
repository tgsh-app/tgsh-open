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
	applicationID      = 0x54474152 // TGAR
	legacyVersion      = 1
	mediaVersion       = 3
	dialogVersion      = 5
	incrementalVersion = 6
	manifestVersion    = 7
	schemaVersion      = manifestVersion
)

// Archive IDs retain the original positive channel IDs and use -id for basic chats.
const archiveIDColumn = ` (id INTEGER PRIMARY KEY CHECK (id != 0 AND id > -9223372036854775808)) STRICT;`

const numericArchiveFK = `channel_id INTEGER NOT NULL REFERENCES channels(id),`
const dialogArchiveFK = `channel_id ANY NOT NULL REFERENCES channels(id),`

const archiveTables = `CREATE TABLE channel_sources (` + numericArchiveFK + sourceFields +
	blobsSchema + `CREATE TABLE message_observations (` + numericArchiveFK + messageFields + messageConstraints

const sourceFields = `
    source TEXT NOT NULL CHECK (source IN ('gotd', 'desktop')),
    name TEXT NOT NULL,
    date_from TEXT NOT NULL,
    date_to TEXT NOT NULL,
    timezone TEXT NOT NULL,
    PRIMARY KEY (channel_id, source, name, date_from, date_to, timezone)
) STRICT;
`

const blobsSchema = `
CREATE TABLE blobs (
    sha256 TEXT PRIMARY KEY NOT NULL,
    data BLOB NOT NULL
) STRICT;
`

const messageFields = `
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
`

const messageConstraints = `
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

const dialogKeyColumn = ` (id ANY PRIMARY KEY CHECK (
    (typeof(id) = 'integer' AND id != 0 AND id > -9223372036854775808) OR
    (typeof(id) = 'text' AND id GLOB 'user:*')
)) STRICT;`

const dialogMessageFields = `
    grouped_id TEXT NOT NULL DEFAULT '',
    media_id TEXT NOT NULL DEFAULT '',
    rendition TEXT NOT NULL DEFAULT '',
    unsupported_type TEXT NOT NULL DEFAULT '',
    user_direction TEXT NOT NULL DEFAULT '',
    CHECK ((typeof(channel_id) = 'integer' AND user_direction = '') OR
           (typeof(channel_id) = 'text' AND source = 'gotd' AND user_direction IN ('incoming', 'outgoing'))),
`

const dialogSchema = `CREATE TABLE channels` + dialogKeyColumn +
	`CREATE TABLE channel_sources (` + dialogArchiveFK + sourceFields + blobsSchema +
	`CREATE TABLE message_observations (` + dialogArchiveFK + messageFields + dialogMessageFields + messageConstraints +
	`CREATE TABLE coverage_observations (` + coverageID + dialogArchiveFK + coverageFields + dialogCoverageFields + coverageConstraints +
	coverageIndex

// Keep existing keys, observation digests, coverage IDs and blobs intact.
// The new tables reference their final parent name while enforcement is off.
const dialogMigration = `CREATE TABLE channels_new` + dialogKeyColumn +
	`CREATE TABLE channel_sources_new (` + dialogArchiveFK + sourceFields +
	`CREATE TABLE message_observations_new (` + dialogArchiveFK + messageFields + dialogMessageFields + messageConstraints +
	`CREATE TABLE coverage_observations_new (` + coverageID + dialogArchiveFK + coverageFields + dialogCoverageFields + coverageConstraints + `
INSERT INTO channels_new SELECT id FROM channels;
INSERT INTO channel_sources_new SELECT * FROM channel_sources;
INSERT INTO message_observations_new SELECT *, '' FROM message_observations;
INSERT INTO coverage_observations_new SELECT * FROM coverage_observations;
DROP TABLE coverage_observations;
DROP TABLE message_observations;
DROP TABLE channel_sources;
DROP TABLE channels;
ALTER TABLE channels_new RENAME TO channels;
ALTER TABLE channel_sources_new RENAME TO channel_sources;
ALTER TABLE message_observations_new RENAME TO message_observations;
ALTER TABLE coverage_observations_new RENAME TO coverage_observations;
` + coverageIndex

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
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	checkForeignKeys := false
	if mode == "rw" && !initialize {
		version, err := readSchemaVersion(ctx, conn)
		if err != nil {
			return err
		}
		if version < dialogVersion {
			// SQLite requires disabling enforcement before the transaction
			// to rebuild a referenced table. This connection is private.
			if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
				return err
			}
			checkForeignKeys = true
		}
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if initialize {
		identity := fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = %d;", applicationID, schemaVersion)
		if _, err := tx.ExecContext(ctx, dialogSchema+incrementalSchema+manifestSchema+identity); err != nil {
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
		if mode == "rw" && version < mediaVersion {
			if _, err := tx.ExecContext(ctx, mediaSchema); err != nil {
				return err
			}
		}
		if mode == "rw" && version < dialogVersion {
			if _, err := tx.ExecContext(ctx, dialogMigration); err != nil {
				return err
			}
		}
		if mode == "rw" && version < incrementalVersion {
			if _, err := tx.ExecContext(ctx, incrementalSchema+incrementalBootstrap); err != nil {
				return err
			}
		}
		if mode == "rw" && version < manifestVersion {
			identity := fmt.Sprintf("PRAGMA user_version = %d;", schemaVersion)
			if _, err := tx.ExecContext(ctx, manifestSchema+identity); err != nil {
				return err
			}
		}
	}
	if err := work(tx); err != nil {
		return err
	}
	if checkForeignKeys {
		var orphaned bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_foreign_key_check)").Scan(&orphaned); err != nil {
			return err
		}
		if orphaned {
			return errors.New("archive migration found invalid foreign keys")
		}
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
