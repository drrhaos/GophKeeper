package tuiclient

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	cClient "gophkeeper/internal/client/configure"
	"gophkeeper/internal/client/grpcclient"
	cServer "gophkeeper/internal/server/configure"
	"gophkeeper/internal/server/grpcmode"
	"gophkeeper/internal/store"
	"gophkeeper/internal/store/mocks"
	"gophkeeper/pkg/proto"

	"github.com/marcusolsson/tui-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// fakeUI заменяет терминал.
type fakeUI struct{ tui.UI }

func (fakeUI) SetFocusChain(tui.FocusChain) {}

func newTestForm(t *testing.T) (*Form, string) {
	t.Helper()
	storage := &store.StorageContext{}
	storage.SetStorage(mocks.NewMemoryStore())
	workPath := t.TempDir()
	server := grpc.NewServer()
	proto.RegisterGophKeeperServer(server, &grpcmode.GophKeeperServer{
		Storage: storage,
		Cfg:     cServer.Config{WorkPath: workPath, SecretKey: "0123456789abcdef0123456789abcdef"},
	})
	listen, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(listen) }()
	t.Cleanup(server.Stop)

	cli, err := grpcclient.Reg(cClient.Config{Address: listen.Addr().String(), Secret: "test"}, "user", "pass")
	require.NoError(t, err)
	fm := &Form{cli: cli, ui: fakeUI{}}
	fm.build()
	require.NoError(t, fm.loadItems())
	return fm, workPath
}

func TestForm_SaveWithoutFile(t *testing.T) {
	fm, _ := newTestForm(t)
	fm.addField(nil)
	id, ok := fm.selected()
	require.True(t, ok)

	fm.nameEdit.SetText("карта")
	fm.dataEdit.SetText("описание")
	fm.cardDateEdit.SetText("12/30")
	fm.setChanged(nil)
	fm.saveField(nil)
	assert.False(t, fm.change)

	require.NoError(t, fm.loadItems())
	saved := fm.listFields.GetData()[id]
	assert.Equal(t, "карта", saved.GetName())
	assert.Equal(t, "описание", saved.GetData())
	assert.Equal(t, "12/30", saved.GetCardDate())
}

func TestForm_CancelRestoresFields(t *testing.T) {
	fm, _ := newTestForm(t)
	fm.addField(nil)
	fm.loginEdit.SetText("черновик")
	fm.setChanged(nil)
	fm.cancelField(nil)
	assert.False(t, fm.change)
	assert.Empty(t, fm.loginEdit.Text())
}

func TestForm_FileLifecycle(t *testing.T) {
	fm, workPath := newTestForm(t)
	fm.addField(nil)
	id, _ := fm.selected()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src.txt"), filepath.Join(dir, "dst.txt")
	require.NoError(t, os.WriteFile(src, []byte("содержимое"), 0o600))

	// Отмена ввода пути возвращает исходные кнопки.
	fm.addFile(nil)
	assert.Equal(t, 4, fm.boxFile.Length())
	fm.cancelFile(nil)
	assert.Equal(t, 5, fm.boxFile.Length())
	assert.False(t, fm.change)

	fm.addFile(nil)
	fm.fileNameEdit.SetText(src)
	fm.saveFile(nil)
	assert.Equal(t, "src.txt", fm.fileNameEdit.Text())
	fm.saveField(nil)
	assert.False(t, fm.change)
	assert.FileExists(t, filepath.Join(workPath, id))

	fm.loadFile(nil)
	fm.fileNameEdit.SetText(dst)
	fm.saveLoadFile(nil)
	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "содержимое", string(got))
	assert.Equal(t, "src.txt", fm.fileNameEdit.Text())

	fm.deleteFile(nil)
	fm.saveField(nil)
	assert.NoFileExists(t, filepath.Join(workPath, id))
	assert.Empty(t, fm.listFields.GetData()[id].GetFileName())
}

func TestForm_EmptyList(t *testing.T) {
	fm, _ := newTestForm(t)
	fm.upList()
	fm.downList()
	fm.saveField(nil)
	fm.deleteField(nil)

	fm.addField(nil)
	fm.deleteField(nil)
	assert.Zero(t, fm.listRows.Length())
}
