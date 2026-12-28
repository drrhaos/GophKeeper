ALTER TABLE public.store
    ADD COLUMN version bigint NOT NULL DEFAULT 1,
    ADD COLUMN file_version bigint NOT NULL DEFAULT 0,
    -- Последняя выданная версия файла, не сбрасывается при откреплении файла.
    ADD COLUMN file_counter bigint NOT NULL DEFAULT 0;

-- Раньше уникальность не проверялась, повторам выдаются новые идентификаторы.
UPDATE public.store s SET uuid = gen_random_uuid()::text
    WHERE EXISTS (SELECT 1 FROM public.store o WHERE o.uuid = s.uuid AND o.id < s.id);
ALTER TABLE public.store ADD CONSTRAINT store_uuid_key UNIQUE (uuid);
