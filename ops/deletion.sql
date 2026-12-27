-- Расширение удаления статей, без изменения маркера RustFS. Только при остановленных клиентах.

-- После очистки сохраняем границу seq и только отпечатки ключей для запоздалых PUT.
CREATE TABLE IF NOT EXISTS public.article_cleanup (
    seq bigint PRIMARY KEY CHECK (seq>0),
    article_id text UNIQUE CHECK (article_id ~ '^[0-9a-f]{64}$'),
    object_keys text[] NOT NULL,
    removed_hashes text[] NOT NULL DEFAULT '{}',
    CHECK (CASE WHEN article_id IS NULL THEN cardinality(object_keys)=0 ELSE cardinality(removed_hashes)=0 END)
);
DO $$
BEGIN
    IF EXISTS (SELECT FROM pg_roles WHERE rolname='afterlink_auditor') THEN
        GRANT SELECT (article_id) ON public.article_cleanup TO afterlink_auditor;
    END IF;
END $$;
