SCHEMA = """
CREATE TABLE jobs (
    id INTEGER PRIMARY KEY,
    article_id INTEGER NOT NULL REFERENCES articles(id),
    mode TEXT NOT NULL CHECK (mode IN ('process','refresh','rebuild')),
    state TEXT NOT NULL DEFAULT 'queued'
        CHECK (state IN ('queued','running','retry_wait','failed','cancelled','succeeded')),
    stage TEXT NOT NULL DEFAULT 'queued',
    attempts INTEGER NOT NULL DEFAULT 0,
    next_at REAL NOT NULL DEFAULT 0,
    owner TEXT,
    token TEXT,
    lease_until REAL NOT NULL DEFAULT 0,
    html TEXT,
    error TEXT,
    batch_id INTEGER REFERENCES batches(id),
    updated_at REAL NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX one_active_job ON jobs(article_id)
    WHERE state IN ('queued','running','retry_wait');
CREATE INDEX article_jobs ON jobs(article_id,id);
CREATE INDEX batch_jobs ON jobs(batch_id,state);
CREATE TABLE archive_versions (
    replaced_by INTEGER PRIMARY KEY REFERENCES jobs(id),
    article_id INTEGER NOT NULL REFERENCES articles(id),
    html TEXT,
    md TEXT,
    status TEXT NOT NULL,
    error TEXT,
    updated_at REAL NOT NULL
);
CREATE TABLE worker_status (
    id INTEGER PRIMARY KEY CHECK(id=1),
    next_request_at REAL NOT NULL DEFAULT 0,
    last_seen REAL
);
INSERT INTO worker_status(id) VALUES(1);
"""
