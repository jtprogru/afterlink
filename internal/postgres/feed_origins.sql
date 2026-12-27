-- Схема 11. При удалении наблюдений внешний ключ feed_keys проверяется для каждой строки.
CREATE INDEX keys_by_feed_identity ON public.feed_keys(feed_id,identity_digest);
ALTER TABLE public.discoveries ADD COLUMN origin_removed boolean NOT NULL DEFAULT false;
