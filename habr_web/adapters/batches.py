SCHEMA = """
CREATE TABLE batches (
    id INTEGER PRIMARY KEY,
    state TEXT NOT NULL DEFAULT 'active' CHECK(state IN ('active','paused','stopped','done')),
    kind TEXT NOT NULL,
    created_at REAL NOT NULL
);
CREATE TABLE schedules (
    id INTEGER PRIMARY KEY,
    period INTEGER NOT NULL,
    zone TEXT NOT NULL,
    cap INTEGER NOT NULL,
    boundary INTEGER NOT NULL,
    cursor INTEGER NOT NULL,
    next_at INTEGER NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX one_schedule ON schedules(enabled) WHERE enabled=1;
CREATE TABLE timer_runs (
    schedule_id INTEGER NOT NULL REFERENCES schedules(id),
    scheduled_at INTEGER NOT NULL,
    run_at REAL NOT NULL,
    reason TEXT NOT NULL,
    batch_id INTEGER REFERENCES batches(id),
    PRIMARY KEY(schedule_id,scheduled_at)
);
"""
