package tuiclient

import (
	"testing"

	"gophkeeper/pkg/proto"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildTree(t *testing.T) {
	names := map[string]string{
		"id-mail":     "Работа/Почта",
		"id-vpn":      "Работа/Сеть/VPN",
		"id-bank":     "банк",
		"id-work":     "Работа",
		"id-spaces":   " / Работа // Архив\nстарый / ",
		"11111111-aa": "Дубль",
		"22222222-bb": "Дубль",
		"33333333-cc": "",
	}
	fields := map[string]*proto.FieldKeep{}
	for id, name := range names {
		fields[id] = &proto.FieldKeep{Name: name}
	}
	assert.Equal(t, []treeRow{
		{label: "Работа/"},
		{label: "├─ Сеть/"},
		{label: "│  └─ VPN", uuid: "id-vpn"},
		{label: "├─ Архив старый", uuid: "id-spaces"},
		{label: "└─ Почта", uuid: "id-mail"},
		{label: "(без имени) 33333333", uuid: "33333333-cc"},
		{label: "банк", uuid: "id-bank"},
		{label: "Дубль 11111111", uuid: "11111111-aa"},
		{label: "Дубль 22222222", uuid: "22222222-bb"},
		{label: "Работа", uuid: "id-work"},
	}, buildTree(fields))
	assert.Empty(t, buildTree(nil))
}

func TestForm_TreeNavigation(t *testing.T) {
	fm, _ := newTestForm(t)
	ids := map[string]string{}
	for _, name := range []string{"b/two", "a/one", "three"} {
		fm.addField(nil)
		id, ok := fm.selected()
		require.True(t, ok)
		fm.nameEdit.SetText(name)
		fm.setChanged(nil)
		fm.saveField(nil)

		// После переименования выбранной остается та же запись.
		assert.Equal(t, id, fm.currentUUID())
		assert.Equal(t, name, fm.nameEdit.Text())
		ids[name] = id
	}

	fm.selectFirst()
	for _, name := range []string{"a/one", "b/two", "three", "a/one"} {
		assert.Equal(t, ids[name], fm.currentUUID())
		assert.Equal(t, name, fm.nameEdit.Text())
		fm.downList()
	}
	fm.selectFirst()
	fm.upList()
	assert.Equal(t, ids["three"], fm.currentUUID())

	fm.selectRecord(ids["a/one"])
	fm.deleteField(nil)
	assert.Equal(t, ids["b/two"], fm.currentUUID())
	assert.Len(t, fm.treeRows, 3)
}
