CREATE TABLE library_meta(instance_id TEXT PRIMARY KEY) STRICT;

CREATE TABLE articles (
    id TEXT PRIMARY KEY CHECK(length(CAST(id AS BLOB))=64 AND length(id)=64 AND id NOT GLOB '*[^0-9a-f]*'),
    adapter TEXT NOT NULL, external_key TEXT NOT NULL, url TEXT NOT NULL,
    seq INTEGER NOT NULL UNIQUE CHECK(seq>0), origin TEXT NOT NULL CHECK(origin IN ('manual','inbox')),
    created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
    title TEXT NOT NULL DEFAULT '', author TEXT NOT NULL DEFAULT '',
    published_at TEXT, modified_at TEXT,
    hubs TEXT NOT NULL DEFAULT '[]' CHECK(json_type(hubs)='array'),
    labels TEXT NOT NULL DEFAULT '[]' CHECK(json_type(labels)='array'), complexity TEXT NOT NULL DEFAULT '',
    current_snapshot_id INTEGER, status TEXT NOT NULL DEFAULT 'waiting' CHECK(status IN ('waiting','html','saved','check')),
    error TEXT, checked_at INTEGER, check_error TEXT, unavailable_since INTEGER,
    UNIQUE(adapter,external_key), FOREIGN KEY(id,current_snapshot_id) REFERENCES snapshots(article_id,id)
) STRICT;
CREATE TRIGGER stable_identity BEFORE UPDATE OF id,adapter,external_key,seq,url,origin ON articles
BEGIN SELECT RAISE(ABORT,'immutable identity'); END;

CREATE TABLE artifacts (
    id INTEGER PRIMARY KEY CHECK(id>0), article_id TEXT NOT NULL REFERENCES articles,
    kind TEXT NOT NULL CHECK(kind IN ('html','md','img')), key TEXT NOT NULL UNIQUE,
    size INTEGER NOT NULL CHECK(size>0), sha256 TEXT NOT NULL CHECK(length(CAST(sha256 AS BLOB))=64 AND length(sha256)=64 AND sha256 NOT GLOB '*[^0-9a-f]*'),
    html_origin TEXT, CHECK(CASE WHEN kind='html' THEN html_origin IS NOT NULL AND html_origin IN ('auto','manual') ELSE html_origin IS NULL END),
    UNIQUE(article_id,id)
) STRICT;
CREATE TABLE snapshots (
    id INTEGER PRIMARY KEY CHECK(id>0), article_id TEXT NOT NULL REFERENCES articles,
    html_id INTEGER NOT NULL, md_id INTEGER, created_at INTEGER NOT NULL, job_id INTEGER NOT NULL,
    metadata TEXT NOT NULL CHECK(json_type(metadata)='object'), UNIQUE(article_id,id),
    FOREIGN KEY(article_id,html_id) REFERENCES artifacts(article_id,id),
    FOREIGN KEY(article_id,md_id) REFERENCES artifacts(article_id,id),
    FOREIGN KEY(article_id,job_id) REFERENCES jobs(article_id,id)
) STRICT;
CREATE TRIGGER valid_snapshot BEFORE INSERT ON snapshots
WHEN (SELECT kind FROM artifacts WHERE id=NEW.html_id) IS NOT 'html'
 OR (NEW.md_id IS NOT NULL AND (SELECT kind FROM artifacts WHERE id=NEW.md_id) IS NOT 'md')
 OR (NEW.md_id IS NULL AND EXISTS(SELECT 1 FROM snapshots WHERE article_id=NEW.article_id))
BEGIN SELECT RAISE(ABORT,'invalid snapshot'); END;
CREATE TRIGGER immutable_snapshot BEFORE UPDATE ON snapshots BEGIN SELECT RAISE(ABORT,'immutable snapshot'); END;
CREATE TRIGGER immutable_artifact BEFORE UPDATE ON artifacts BEGIN SELECT RAISE(ABORT,'immutable artifact'); END;
CREATE TABLE images (
    article_id TEXT NOT NULL, html_id INTEGER NOT NULL, url_hash TEXT NOT NULL CHECK(length(CAST(url_hash AS BLOB))=64 AND length(url_hash)=64 AND url_hash NOT GLOB '*[^0-9a-f]*'),
    img_id INTEGER NOT NULL, mime TEXT NOT NULL CHECK(mime IN ('image/png','image/jpeg','image/gif','image/webp')),
    PRIMARY KEY(article_id,html_id,url_hash),
    FOREIGN KEY(article_id,html_id) REFERENCES artifacts(article_id,id),
    FOREIGN KEY(article_id,img_id) REFERENCES artifacts(article_id,id)
) STRICT;
CREATE TRIGGER valid_image BEFORE INSERT ON images WHEN (SELECT kind FROM artifacts WHERE id=NEW.html_id) IS NOT 'html'
 OR (SELECT kind FROM artifacts WHERE id=NEW.img_id) IS NOT 'img' BEGIN SELECT RAISE(ABORT,'invalid image'); END;

CREATE TABLE batches (
    id INTEGER PRIMARY KEY CHECK(id>0), kind TEXT NOT NULL CHECK(kind IN ('single','manual','retry','timer')),
    state TEXT NOT NULL DEFAULT 'active' CHECK(state IN ('active','paused','stopped','done')), created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE jobs (
    id INTEGER PRIMARY KEY CHECK(id>0), article_id TEXT NOT NULL REFERENCES articles, batch_id INTEGER NOT NULL REFERENCES batches,
    operation TEXT NOT NULL CHECK(operation IN ('process','refresh','rebuild','images','browser')),
    stage TEXT NOT NULL DEFAULT 'queued' CHECK(stage IN ('queued','download','verify','convert','illustrations','images','publish','done')),
    state TEXT NOT NULL DEFAULT 'queued' CHECK(state IN ('queued','running','retry_wait','failed','succeeded','cancelled')),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK(attempts>=0), next_at INTEGER NOT NULL DEFAULT 0,
    token TEXT, lease_until INTEGER, html_id INTEGER, error TEXT, warning TEXT,
    source_failure INTEGER NOT NULL DEFAULT 0 CHECK(source_failure IN (0,1)), updated_at INTEGER NOT NULL,
    redirect_url TEXT, redirect_hops INTEGER NOT NULL DEFAULT 0,
    CHECK((redirect_url IS NULL AND redirect_hops=0) OR (redirect_url IS NOT NULL AND redirect_hops BETWEEN 1 AND 3)),
    CHECK((state='running')=(token IS NOT NULL) AND (state='running')=(lease_until IS NOT NULL)),
    UNIQUE(article_id,id), FOREIGN KEY(article_id,html_id) REFERENCES artifacts(article_id,id)
) STRICT;
CREATE UNIQUE INDEX one_active_job ON jobs(article_id) WHERE state IN ('queued','running','retry_wait');
CREATE INDEX batch_jobs ON jobs(batch_id,state);
CREATE INDEX due_jobs ON jobs(state,next_at);
CREATE TABLE worker_status (id INTEGER PRIMARY KEY CHECK(id=1), heartbeat_at INTEGER NOT NULL) STRICT;
CREATE TABLE http_limits (key TEXT PRIMARY KEY, until INTEGER NOT NULL, reason TEXT NOT NULL CHECK(reason IN ('spacing','rate_limit'))) STRICT;

CREATE VIEW library AS
WITH facts AS (
    SELECT a.*,coalesce(v.html_id,0) html_id,coalesce(v.md_id,0) md_id,coalesce(h.html_origin,'') html_origin,
        j.id IS NOT NULL busy, b.state IS 'paused' paused,
        a.status='saved' AND h.html_origin IS 'manual' AND v.md_id IS NOT NULL manual_pair,
        (SELECT id FROM jobs f WHERE f.article_id=a.id AND f.state IN ('succeeded','failed') ORDER BY id DESC LIMIT 1) last_done
    FROM articles a LEFT JOIN snapshots v ON v.id=a.current_snapshot_id LEFT JOIN artifacts h ON h.id=v.html_id
    LEFT JOIN jobs j ON j.article_id=a.id AND j.state IN ('queued','running','retry_wait') LEFT JOIN batches b ON b.id=j.batch_id
), candidates AS (
    SELECT facts.*,coalesce(CASE WHEN manual_pair THEN (
        SELECT f.id FROM jobs f WHERE f.article_id=facts.id AND f.state='failed'
        AND NOT (f.operation='refresh' AND f.source_failure AND f.html_id IS NULL)
        AND NOT EXISTS (SELECT 1 FROM jobs s WHERE s.article_id=f.article_id AND s.id>f.id AND s.state='succeeded'
            AND CASE WHEN f.operation='images' THEN s.operation='images' OR s.html_id IS NOT f.html_id ELSE s.operation!='images' END)
        ORDER BY f.id DESC LIMIT 1)
    ELSE (SELECT id FROM jobs WHERE id=facts.last_done AND state='failed') END,0) candidate FROM facts
)
SELECT candidates.*, CASE WHEN busy OR status='check' THEN 0 ELSE candidate END retry_id,
    coalesce(error,'')!='' OR candidate!=0 OR (NOT manual_pair AND unavailable_since IS NOT NULL) has_error FROM candidates;

CREATE TABLE schedules (
    id INTEGER PRIMARY KEY CHECK(id>0), period INTEGER NOT NULL CHECK(period BETWEEN 1 AND 525600), zone TEXT NOT NULL,
    cap INTEGER NOT NULL CHECK(cap>0), boundary INTEGER NOT NULL, cursor INTEGER NOT NULL CHECK(cursor>=boundary),
    next_at INTEGER NOT NULL, enabled INTEGER NOT NULL CHECK(enabled IN (0,1))
) STRICT;
CREATE UNIQUE INDEX one_schedule ON schedules(enabled) WHERE enabled=1;
CREATE TABLE timer_runs (
    schedule_id INTEGER NOT NULL REFERENCES schedules, scheduled_at INTEGER NOT NULL, run_at INTEGER NOT NULL,
    reason TEXT NOT NULL CHECK(reason IN ('overlap','catchup','scheduled','empty')), batch_id INTEGER REFERENCES batches,
    first_seq INTEGER, last_seq INTEGER, PRIMARY KEY(schedule_id,scheduled_at)
) STRICT;

CREATE TABLE sources (
    source_id INTEGER PRIMARY KEY CHECK(source_id>0), name TEXT NOT NULL, home_url TEXT NOT NULL, question TEXT NOT NULL DEFAULT '', revision INTEGER NOT NULL DEFAULT 1
) STRICT;
CREATE TABLE source_scopes (
    source_id INTEGER NOT NULL REFERENCES sources, host TEXT NOT NULL, path_prefix TEXT NOT NULL, PRIMARY KEY(source_id,host,path_prefix)
) STRICT;
CREATE TABLE feeds (
    feed_id INTEGER PRIMARY KEY CHECK(feed_id>0), url TEXT NOT NULL UNIQUE,
    interval_minutes INTEGER NOT NULL DEFAULT 30 CHECK(interval_minutes BETWEEN 5 AND 1440), format TEXT,
    last_attempt_at INTEGER, last_success_at INTEGER, next_poll_at INTEGER NOT NULL DEFAULT 0, retry_at INTEGER,
    attempts INTEGER NOT NULL DEFAULT 0 CHECK(attempts>=0), error_count INTEGER NOT NULL DEFAULT 0 CHECK(error_count>=0),
    error_code TEXT, blocked_reason TEXT, etag TEXT, last_modified TEXT, lease_token TEXT, lease_until INTEGER,
    revision INTEGER NOT NULL DEFAULT 1, summary TEXT NOT NULL DEFAULT '', CHECK((lease_token IS NULL)=(lease_until IS NULL))
) STRICT;
CREATE INDEX due_feeds ON feeds(coalesce(retry_at,next_poll_at)) WHERE blocked_reason IS NULL;
CREATE TABLE subscriptions (
    subscription_id INTEGER PRIMARY KEY CHECK(subscription_id>0), source_id INTEGER NOT NULL REFERENCES sources,
    feed_id INTEGER NOT NULL REFERENCES feeds, state TEXT NOT NULL DEFAULT 'paused' CHECK(state IN ('paused','priming','active','retired')),
    enabled_at INTEGER, baseline_at INTEGER, UNIQUE(source_id,feed_id), UNIQUE(subscription_id,feed_id)
) STRICT;
CREATE INDEX active_subscriptions ON subscriptions(feed_id,state);
CREATE TABLE feed_keys (
    feed_id INTEGER NOT NULL REFERENCES feeds, item_key TEXT NOT NULL, identity_digest TEXT NOT NULL, PRIMARY KEY(feed_id,item_key)
) STRICT;
CREATE TABLE subscription_seen (
    subscription_id INTEGER NOT NULL REFERENCES subscriptions, identity_digest TEXT NOT NULL, PRIMARY KEY(subscription_id,identity_digest)
) STRICT;
CREATE TABLE discoveries (
    discovery_id INTEGER PRIMARY KEY CHECK(discovery_id>0), identity TEXT NOT NULL UNIQUE, url TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '', author TEXT NOT NULL DEFAULT '', published_at TEXT,
    first_seen_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL,
    decision TEXT NOT NULL DEFAULT 'new' CHECK(decision IN ('new','skipped','saved')), article_id TEXT REFERENCES articles,
    CHECK(decision!='saved' OR article_id IS NOT NULL)
) STRICT;
CREATE INDEX inbox_order ON discoveries(decision,first_seen_at,discovery_id);
CREATE INDEX saved_discoveries ON discoveries(article_id);
CREATE TABLE discovery_origins (
    discovery_id INTEGER NOT NULL REFERENCES discoveries, subscription_id INTEGER NOT NULL, feed_id INTEGER NOT NULL,
    item_key TEXT NOT NULL, first_seen_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL,
    PRIMARY KEY(discovery_id,subscription_id,item_key), FOREIGN KEY(subscription_id,feed_id) REFERENCES subscriptions(subscription_id,feed_id),
    FOREIGN KEY(feed_id,item_key) REFERENCES feed_keys(feed_id,item_key)
) STRICT;
CREATE INDEX origins_by_subscription ON discovery_origins(subscription_id,discovery_id);
