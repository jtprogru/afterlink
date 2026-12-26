-- The checkpoint and the final snapshot share one job's image reservations.
CREATE TABLE public.images (
    article_id text NOT NULL, operation_id text NOT NULL,
    url_hash text NOT NULL CHECK (url_hash ~ '^[0-9a-f]{64}$'),
    object_key text NOT NULL UNIQUE,
    size bigint NOT NULL CHECK (size BETWEEN 1 AND 8388608),
    sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    mime text NOT NULL CHECK (mime IN ('image/png','image/jpeg','image/gif','image/webp')),
    img_id bigint UNIQUE,
    PRIMARY KEY (operation_id,url_hash),
    FOREIGN KEY (article_id,operation_id) REFERENCES public.jobs(article_id,operation_id),
    FOREIGN KEY (article_id,img_id) REFERENCES public.artifacts(article_id,id)
);
