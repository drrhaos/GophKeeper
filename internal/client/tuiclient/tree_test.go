package tuiclient

import (
	"testing"

	"gophkeeper/internal/client/keeper"

	"github.com/stretchr/testify/assert"
)

func TestBuildTree(t *testing.T) {
	t.Parallel()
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
	var records []keeper.Record
	for id, name := range names {
		records = append(records, keeper.Record{ID: id, Name: name})
	}
	var got []treeRow
	for _, row := range buildTree(records, nil) {
		got = append(got, treeRow{label: row.label, uuid: row.uuid})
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
	}, got)
	assert.Empty(t, buildTree(nil, nil))
}

func TestBuildTree_Collapsed(t *testing.T) {
	t.Parallel()
	records := []keeper.Record{{ID: "1", Name: "a/b/x"}, {ID: "2", Name: "a/y"}, {ID: "3", Name: "z"}}
	rows := buildTree(records, map[string]bool{"a/": true})
	assert.Len(t, rows, 2)
	assert.Equal(t, treeRow{label: "a/", folder: "a/", total: 2, collapsed: true}, rows[0])
}

func TestClean(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "красный", clean("\x1b[31mкрасный\x1b[0m"))
	assert.Equal(t, "a b]0;title", clean("a\nb\x1b]0;title\x07"))
	assert.Equal(t, "exe.txt", clean("\u202eexe.txt"))
	assert.Equal(t, "a?b", clean("a\xffb"))
}

func TestSafeFileName(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"../../.bashrc": ".bashrc", `C:\x\a?.txt`: "a_.txt", "..": "file", "": "file", "док.pdf": "док.pdf",
	} {
		assert.Equal(t, want, safeFileName(in), in)
	}
}
