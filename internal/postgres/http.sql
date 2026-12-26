CREATE TABLE public.http_limits (
    key text PRIMARY KEY,
    until bigint NOT NULL,
    reason text NOT NULL CHECK (reason IN ('spacing','rate_limit'))
);
