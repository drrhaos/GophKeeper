// Package grpcclient реализует интерфейс взаимодействия с GRPC сервером.
package grpcclient

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	cClient "gophkeeper/internal/client/configure"
	cServer "gophkeeper/internal/server/configure"
	"gophkeeper/internal/server/grpcmode"
	"gophkeeper/internal/store"
	"gophkeeper/internal/store/mocks"
	"gophkeeper/internal/testcert"
	"gophkeeper/pkg/proto"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// startServer запускает TLS сервер с хранилищем в памяти.
func startServer(t *testing.T) (cfg cClient.Config, workPath string) {
	t.Helper()
	certFile, keyFile := testcert.Write(t)
	creds, err := credentials.NewServerTLSFromFile(certFile, keyFile)
	require.NoError(t, err)

	storage := &store.StorageContext{}
	storage.SetStorage(mocks.NewMemoryStore())
	workPath = t.TempDir()
	server := grpc.NewServer(grpc.Creds(creds))
	proto.RegisterGophKeeperServer(server, &grpcmode.GophKeeperServer{
		Storage: storage,
		Cfg:     cServer.Config{WorkPath: workPath, SecretKey: "0123456789abcdef0123456789abcdef"},
	})

	listen, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(listen) }()
	t.Cleanup(server.Stop)

	return cClient.Config{Address: listen.Addr().String(), CAFile: certFile, Secret: "test"}, workPath
}

func addField(t *testing.T, client *GRPCClient, field *proto.FieldKeep) string {
	t.Helper()
	res, err := client.AddField(&proto.AddFieldKeepRequest{Data: field})
	require.NoError(t, err)
	return res.GetUuid()
}

func TestRegisterAndLogin(t *testing.T) {
	cfg, _ := startServer(t)

	reg, err := Reg(cfg, "user", "pass")
	require.NoError(t, err)
	id := addField(t, reg, &proto.FieldKeep{Name: "bank", Password: "hunter2"})

	_, err = Reg(cfg, "user", "pass")
	assert.Error(t, err)
	_, err = Reg(cfg, "", "")
	assert.Error(t, err)
	_, err = Connect(cfg, "user", "wrong")
	assert.Error(t, err)

	client, err := Connect(cfg, "user", "pass")
	require.NoError(t, err)
	list, err := client.GetListFields()
	require.NoError(t, err)
	assert.Equal(t, "hunter2", list.GetData()[id].GetPassword())
	assert.Equal(t, "bank", list.GetData()[id].GetName())
}

func TestConnect_EmptySecret(t *testing.T) {
	cfg, _ := startServer(t)
	cfg.Secret = ""
	_, err := Reg(cfg, "user", "pass")
	assert.Error(t, err)
}

func TestGetListFields_WrongSecret(t *testing.T) {
	cfg, _ := startServer(t)
	client, err := Reg(cfg, "user", "pass")
	require.NoError(t, err)
	addField(t, client, &proto.FieldKeep{Password: "hunter2"})

	cfg.Secret = "other"
	client, err = Connect(cfg, "user", "pass")
	require.NoError(t, err)
	list, err := client.GetListFields()
	assert.Error(t, err)
	assert.Empty(t, list.GetData())
}

func TestSaveAndDeleteField(t *testing.T) {
	cfg, _ := startServer(t)
	client, err := Reg(cfg, "user", "pass")
	require.NoError(t, err)
	id := addField(t, client, &proto.FieldKeep{})

	res, err := client.SaveField(&proto.EditFieldKeepRequest{Uuid: id, Data: &proto.FieldKeep{CardDate: "12/30"}})
	require.NoError(t, err)
	assert.Equal(t, "12/30", res.GetData().GetCardDate())

	_, err = client.DelField(&proto.DeleteFieldKeepRequest{Uuid: id})
	require.NoError(t, err)
	_, err = client.DelField(&proto.DeleteFieldKeepRequest{Uuid: id})
	assert.Error(t, err)
}

func TestUploadDownload(t *testing.T) {
	cfg, workPath := startServer(t)
	client, err := Reg(cfg, "user", "pass")
	require.NoError(t, err)
	id := addField(t, client, &proto.FieldKeep{FileName: "src.bin"})

	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src.bin"), filepath.Join(dir, "dst.bin")
	for _, size := range []int{0, 1500, 300_000} {
		want := bytes.Repeat([]byte("a"), size)
		require.NoError(t, os.WriteFile(src, want, 0o600))
		require.NoError(t, client.Upload(context.Background(), id, src))

		stored, err := os.ReadFile(filepath.Join(workPath, id))
		require.NoError(t, err)
		assert.NotContains(t, string(stored), "aaaaaaaa", "файл хранится в открытом виде")

		require.NoError(t, client.Download(context.Background(), id, dst))
		got, err := os.ReadFile(dst)
		require.NoError(t, err)
		assert.True(t, bytes.Equal(want, got), "size %d, got %d", size, len(got))
	}

	// Чужая запись недоступна, а существующий файл не портится.
	other, err := Reg(cfg, "other", "pass")
	require.NoError(t, err)
	assert.Error(t, other.Upload(context.Background(), id, src))
	require.NoError(t, os.WriteFile(dst, []byte("keep"), 0o600))
	assert.Error(t, other.Download(context.Background(), id, dst))
	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "keep", string(got))

	left, err := filepath.Glob(filepath.Join(dir, ".gophkeeper-*"))
	require.NoError(t, err)
	assert.Empty(t, left)
}
