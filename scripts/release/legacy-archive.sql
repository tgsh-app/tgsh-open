-- Synthetic archive schema v1 with one message and one distinct attachment.
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;
BEGIN;
PRAGMA application_id = 1413955922;
PRAGMA user_version = 1;

CREATE TABLE channels (id INTEGER PRIMARY KEY CHECK (id > 0)) STRICT;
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

INSERT INTO channels VALUES (725);
INSERT INTO channel_sources VALUES (725, 'desktop', 'Legacy synthetic channel', '', '', '');
INSERT INTO blobs VALUES (
    '594d3e58ae4705a13c0f43024828eb564f3014bc469dbc129e19018365de0680',
    CAST('Legacy synthetic attachment.' || char(10) AS BLOB)
);
INSERT INTO message_observations VALUES (
    725, 1, 'desktop', '5fdec5c758d44b5c302ca87d80e0675e29ed4e1270f873bec27086382423367c',
    122, 'Legacy synthetic message', 'document', 'stored', 'legacy.txt', 'legacy.txt', 'text/plain',
    29, NULL, NULL, '594d3e58ae4705a13c0f43024828eb564f3014bc469dbc129e19018365de0680'
);
COMMIT;
