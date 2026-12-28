ALTER TABLE public.store DROP CONSTRAINT IF EXISTS store_uuid_key;
ALTER TABLE public.store
    DROP COLUMN IF EXISTS file_counter,
    DROP COLUMN IF EXISTS file_version,
    DROP COLUMN IF EXISTS version;
