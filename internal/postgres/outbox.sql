ALTER TABLE public.outbox
    ADD COLUMN event_id bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
    ADD COLUMN kind text NOT NULL DEFAULT 'index' CHECK (kind='index'),
    ADD COLUMN next_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    ADD COLUMN attempts integer NOT NULL DEFAULT 0 CHECK (attempts>=0),
    ADD COLUMN token text,
    ADD COLUMN lease_until timestamptz,
    ADD CHECK ((token IS NULL) = (lease_until IS NULL)),
    ADD CHECK (delivered_at IS NULL OR token IS NULL);
DROP INDEX public.pending_events;
CREATE INDEX pending_events ON public.outbox(next_at,event_id) WHERE delivered_at IS NULL;

CREATE TABLE public.metadata_overrides (
    article_id text NOT NULL, snapshot_id bigint NOT NULL,
    title text NOT NULL, author text NOT NULL, imported_metadata jsonb,
    PRIMARY KEY (article_id,snapshot_id),
    FOREIGN KEY (article_id,snapshot_id) REFERENCES public.snapshots(article_id,id)
);
