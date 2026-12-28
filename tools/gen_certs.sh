#!/bin/bash
# Создает локальный CA и сертификат сервера. Ключи не должны попадать в git.
# Использование: ./tools/gen_certs.sh [каталог] [доп. SAN, например DNS:keeper.example.com]
set -euo pipefail
umask 077

dir="${1:-$(dirname "$0")/../cmd/server/certs}"
san="DNS:localhost,IP:127.0.0.1${2:+,$2}"
mkdir -p "$dir"
cd "$dir"

openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 3650 \
  -subj "/O=GophKeeper/CN=GophKeeper CA" \
  -addext "keyUsage=critical,keyCertSign,cRLSign" \
  -keyout ca.key -out ca.crt

openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
  -subj "/O=GophKeeper/CN=localhost" -keyout server.key -out server.csr

openssl x509 -req -in server.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 825 \
  -extfile <(printf 'subjectAltName=%s\nbasicConstraints=critical,CA:FALSE\nextendedKeyUsage=serverAuth\n' "$san") \
  -out server.crt
rm -f server.csr
