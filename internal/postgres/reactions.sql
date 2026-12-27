-- Расширение отметок v1. Отсутствие оценки не зависит от решения об отборе.
ALTER TABLE public.discoveries ADD COLUMN reaction text
    CONSTRAINT discovery_reaction_v1 CHECK (reaction IN ('like', 'dislike'));
