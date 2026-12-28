-- UUID удаленных записей: по ним клиенты отличают удаление от потери данных.
CREATE TABLE public.deleted
(
    uuid character varying NOT NULL PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES public.users (id) ON DELETE CASCADE,
    deleted_at timestamp with time zone NOT NULL
);
CREATE INDEX deleted_user_id ON public.deleted (user_id);
