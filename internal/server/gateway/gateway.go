// Package gateway передает адрес клиента от REST шлюза gRPC серверу того же процесса.
package gateway

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"net"
	"net/http"
	"strings"

	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
)

// addressKey ключ метаданных со значением "<секрет> <адрес>".
const addressKey = "x-gophkeeper-client"

// secret создается при запуске и не покидает процесс (соединение шлюза с gRPC
// сервером локальное и зашифровано), поэтому клиент не может подделать адрес.
var secret = rand.Text()

// Metadata возвращает метаданные с адресом HTTP клиента. Заголовки пересылки
// не учитываются: их значение задает клиент.
func Metadata(request *http.Request) metadata.MD {
	return metadata.Pairs(addressKey, secret+" "+host(request.RemoteAddr))
}

// ClientAddress возвращает IP клиента gRPC запроса, а для запроса через шлюз - IP
// клиента HTTP.
func ClientAddress(ctx context.Context) string {
	if address, ok := httpClient(ctx); ok {
		return address
	}
	if p, ok := peer.FromContext(ctx); ok {
		return host(p.Addr.String())
	}
	return ""
}

// IsGateway сообщает, что gRPC запрос пришел через REST шлюз этого процесса.
func IsGateway(ctx context.Context) bool {
	_, ok := httpClient(ctx)
	return ok
}

func httpClient(ctx context.Context) (address string, ok bool) {
	for _, value := range metadata.ValueFromIncomingContext(ctx, addressKey) {
		got, address, ok := strings.Cut(value, " ")
		if ok && subtle.ConstantTimeCompare([]byte(got), []byte(secret)) == 1 {
			return address, true
		}
	}
	return "", false
}

func host(address string) string {
	ip, _, err := net.SplitHostPort(address)
	if err != nil {
		return address
	}
	return ip
}
