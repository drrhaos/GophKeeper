FROM golang:1.26-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download && go mod verify

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /gophkeeper-server ./cmd/server

FROM alpine:3

RUN adduser -D -u 10001 gophkeeper && install -d -o gophkeeper -m 700 /data
COPY --from=build /gophkeeper-server /usr/local/bin/gophkeeper-server
COPY swagger-ui /usr/share/gophkeeper/swagger-ui

ENV WORK_PATH=/data STATIC_PATH=/usr/share/gophkeeper/swagger-ui
USER gophkeeper
VOLUME /data
EXPOSE 8080 8081
ENTRYPOINT ["gophkeeper-server"]
