-- Применять перед расширением схемы в той же транзакции psql -1 -f -.
DO $$
BEGIN
    IF current_user <> 'afterlink' OR NOT EXISTS (
        SELECT FROM public.library_meta WHERE singleton AND ready AND schema_version=11 FOR UPDATE
    ) OR EXISTS (
        SELECT FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND backend_type='client backend'
    ) OR NOT pg_try_advisory_xact_lock(hashtextextended('afterlink:offline',0)) THEN
        RAISE EXCEPTION 'Нужна остановленная библиотека схемы 11';
    END IF;
END $$;
