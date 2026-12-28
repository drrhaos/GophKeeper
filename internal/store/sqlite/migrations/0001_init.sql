CREATE TABLE users
(
    id integer PRIMARY KEY,
    login text NOT NULL UNIQUE,
    password text NOT NULL,
    wrapped_key blob NOT NULL DEFAULT x'',
    session text NOT NULL,
    registered_at timestamp NOT NULL,
    last_time timestamp NOT NULL
);

CREATE TABLE store
(
    id integer PRIMARY KEY,
    user_id integer NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    uuid text NOT NULL UNIQUE,
    name text NOT NULL,
    login text NOT NULL,
    password text NOT NULL,
    data text NOT NULL,
    card_number text NOT NULL,
    card_cvc text NOT NULL,
    card_date text NOT NULL,
    card_owner text NOT NULL,
    file_name text NOT NULL,
    update_at timestamp NOT NULL,
    version integer NOT NULL DEFAULT 1,
    file_version integer NOT NULL DEFAULT 0,
    -- Последняя выданная версия файла, не сбрасывается при откреплении файла.
    file_counter integer NOT NULL DEFAULT 0
);

CREATE INDEX store_user_id ON store (user_id);
