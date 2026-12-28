package tuiclient

import (
	"sort"
	"strings"

	"gophkeeper/internal/client/keeper"
)

const (
	pathSeparator = "/"
	unnamedLabel  = "(без имени)"
	shortIDLen    = 8
)

// treeRow описывает строку дерева. У папок uuid пуст.
type treeRow struct {
	label     string
	uuid      string
	folder    string // полный путь папки, у записей пуст
	indent    int    // длина отступа в label в байтах
	total     int    // число записей в папке вместе с вложенными
	collapsed bool
	pending   bool
}

// key возвращает ключ строки, который не меняется при перестройке дерева.
func (r treeRow) key() string {
	if r.uuid != "" {
		return recordKey(r.uuid)
	}
	return folderKey(r.folder)
}

func recordKey(id string) string { return "r:" + id }

func folderKey(path string) string { return "f:" + path }

type treeLeaf struct {
	name    string
	uuid    string
	pending bool
}

type treeNode struct {
	folders map[string]*treeNode
	leaves  []treeLeaf
}

func newTreeNode() *treeNode {
	return &treeNode{folders: map[string]*treeNode{}}
}

// splitName делит имя вида "Работа/Почта" на папки и имя записи.
func splitName(name string) (folders []string, leaf string) {
	var parts []string
	for _, part := range strings.Split(clean(name), pathSeparator) {
		// Fields заодно убирает переводы строк, которые ломают список.
		if part = strings.Join(strings.Fields(part), " "); part != "" {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return nil, unnamedLabel
	}
	return parts[:len(parts)-1], parts[len(parts)-1]
}

// buildTree строит дерево имен записей: сначала папки, затем записи по алфавиту.
// Содержимое папок из collapsed пропускается.
func buildTree(records []keeper.Record, collapsed map[string]bool) []treeRow {
	root := newTreeNode()
	for _, rec := range records {
		folders, leaf := splitName(rec.Name)
		node := root
		for _, folder := range folders {
			if node.folders[folder] == nil {
				node.folders[folder] = newTreeNode()
			}
			node = node.folders[folder]
		}
		node.leaves = append(node.leaves, treeLeaf{name: leaf, uuid: rec.ID, pending: rec.Pending})
	}
	return root.rows("", "", true, collapsed)
}

// total возвращает число записей в папке и ее подпапках.
func (n *treeNode) total() int {
	total := len(n.leaves)
	for _, folder := range n.folders {
		total += folder.total()
	}
	return total
}

func less(a, b string) bool {
	if la, lb := strings.ToLower(a), strings.ToLower(b); la != lb {
		return la < lb
	}
	return a < b
}

func (n *treeNode) rows(indent string, path string, isRoot bool, collapsed map[string]bool) []treeRow {
	names := make([]string, 0, len(n.folders))
	for name := range n.folders {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return less(names[i], names[j]) })

	count := map[string]int{}
	for _, leaf := range n.leaves {
		count[leaf.name]++
	}
	sort.Slice(n.leaves, func(i, j int) bool {
		a, b := n.leaves[i], n.leaves[j]
		if a.name != b.name {
			return less(a.name, b.name)
		}
		return a.uuid < b.uuid
	})

	var rows []treeRow
	total := len(names) + len(n.leaves)
	// next возвращает отступы очередного элемента и его потомков.
	next := func(i int) (own string, children string) {
		switch {
		case isRoot:
			return "", ""
		case i == total-1:
			return indent + "└─ ", indent + "   "
		default:
			return indent + "├─ ", indent + "│  "
		}
	}
	for i, name := range names {
		own, children := next(i)
		folder := path + name + pathSeparator
		row := treeRow{
			label: own + name + pathSeparator, folder: folder, indent: len(own),
			total: n.folders[name].total(), collapsed: collapsed[folder],
		}
		rows = append(rows, row)
		if !row.collapsed {
			rows = append(rows, n.folders[name].rows(children, folder, false, collapsed)...)
		}
	}
	for i, leaf := range n.leaves {
		own, _ := next(len(names) + i)
		label := own + leaf.name
		// Одинаковые имена различаем началом идентификатора.
		if count[leaf.name] > 1 || leaf.name == unnamedLabel {
			label += " " + leaf.uuid[:min(shortIDLen, len(leaf.uuid))]
		}
		rows = append(rows, treeRow{label: label, uuid: leaf.uuid, indent: len(own), pending: leaf.pending})
	}
	return rows
}
