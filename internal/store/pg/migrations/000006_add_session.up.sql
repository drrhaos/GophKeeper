-- Случайное значение меняется вместе с паролем и отзывает выданные токены.
ALTER TABLE public.users ADD COLUMN session character varying NOT NULL DEFAULT '';
