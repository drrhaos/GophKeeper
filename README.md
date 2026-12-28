# Менеджер паролей GophKeeper

GophKeeper представляет собой клиент-серверную систему, позволяющую пользователю надёжно и безопасно хранить логины, пароли, бинарные данные и прочую приватную информацию.

## Сертификаты

Клиент и сервер общаются по TLS. Создайте локальный CA и сертификат сервера:

```
./tools/gen_certs.sh
```

Файлы появятся в `cmd/server/certs`. Они не хранятся в git, приватные ключи никому не передавайте. Клиенту нужен только `ca.crt`. Сертификат сервера действует 825 дней, для продления запустите скрипт еще раз и раздайте клиентам новый `ca.crt`.

## Сервер

Для запуска сервера создайте в корне проекта файл .env и задайте параметры.
```
PORT=8080
PORT_REST=8081
POSTGRES_DB=gophkeeper
POSTGRES_USER=postgres
POSTGRES_PASSWORD=example
PGADMIN_DEFAULT_EMAIL=postgres@eample.com
PGADMIN_DEFAULT_PASSWORD=example
SECRET_KEY=<результат команды openssl rand -hex 32>
DATABASE_DSN="postgres://$POSTGRES_USER:$POSTGRES_PASSWORD@db:5432/gophkeeper?sslmode=disable"

```

`SECRET_KEY` - ключ подписи токенов, не короче 32 символов. Без него сервер не запустится.

Далее запустите сервер коммандой.

```
docker compose -f docker-compose.yml build
docker compose -f docker-compose.yml up -d
```

При обновлении со старой версии миграция добавляет уникальность логинов. Если в базе есть пользователи с одинаковым логином, она завершится ошибкой. Найти их можно до обновления запросом `SELECT login, count(*) FROM users GROUP BY login HAVING count(*) > 1;`.

Возможные параметры запуска сервера 
```
Usage of ./cmd/server/server:
  -c string
        Путь до сертификата (default "./certs/server.crt")
  -d string
        Сетевой адрес базя данных postgres://postgres:postgres@postgres:5432/praktikum?sslmode=disable
  -g string
        Сетевой порт grpc (default "8080")
  -k string
        Путь до файла ключа (default "./certs/server.key")
  -r string
        Сетевой порт rest (default "8081")
  -s string
        Путь до файлов статики  (default "../../swagger-ui/")
  -w string
        Путь до рабочей дирректории (default "./data")
```

## Клиент

![tui](/screenshot.png?raw=true)

Для сборки и запуска клиента выполните команду.

```
./tools/build_client.sh
./cmd/client/client -c ./cmd/server/certs/ca.crt -s <ключ шифрования>
```

Ключом шифрования защищаются записи и файлы до отправки на сервер. Он обязателен, его можно задать и переменной `SECRET`. Восстановить данные без ключа нельзя. Записи, созданные старой версией с ключом по умолчанию, открываются с `-s test`.

Возможные параметры запуска клиента 

```
Usage of ./cmd/client/client:
  -c string
        Путь до файла CA (default "./ca.crt")
  -g string
        Сетевой адрес grpc host:port (default "127.0.0.1:8080")
  -s string
        Ключ шифрования (обязательный)
```
