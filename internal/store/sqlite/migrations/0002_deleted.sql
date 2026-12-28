-- UUID удаленных записей: по ним клиенты отличают удаление от потери данных.
CREATE TABLE deleted
(
    uuid text NOT NULL PRIMARY KEY,
    user_id integer NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    deleted_at timestamp NOT NULL
);
CREATE INDEX deleted_user_id ON deleted (user_id);
