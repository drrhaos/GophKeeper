package tuiclient

import (
	"sort"
	"strings"

	"gophkeeper/pkg/proto"
)

const (
	pathSeparator = "/"
	unnamedLabel  = "(без имени)"
	shortIDLen    = 8
)

// treeRow описывает строку дерева. У папок uuid пуст.
type treeRow struct {
	label string
	uuid  string
}

type treeLeaf struct {
	name string
	uuid string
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
	for _, part := range strings.Split(name, pathSeparator) {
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
func buildTree(fields map[string]*proto.FieldKeep) []treeRow {
	root := newTreeNode()
	for uuid, field := range fields {
		folders, leaf := splitName(field.GetName())
		node := root
		for _, folder := range folders {
			if node.folders[folder] == nil {
				node.folders[folder] = newTreeNode()
			}
			node = node.folders[folder]
		}
		node.leaves = append(node.leaves, treeLeaf{name: leaf, uuid: uuid})
	}
	return root.rows("", true)
}

func less(a, b string) bool {
	if la, lb := strings.ToLower(a), strings.ToLower(b); la != lb {
		return la < lb
	}
	return a < b
}

func (n *treeNode) rows(indent string, isRoot bool) []treeRow {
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
		rows = append(rows, treeRow{label: own + name + pathSeparator})
		rows = append(rows, n.folders[name].rows(children, false)...)
	}
	for i, leaf := range n.leaves {
		own, _ := next(len(names) + i)
		label := own + leaf.name
		// Одинаковые имена различаем началом идентификатора.
		if count[leaf.name] > 1 || leaf.name == unnamedLabel {
			label += " " + leaf.uuid[:min(shortIDLen, len(leaf.uuid))]
		}
		rows = append(rows, treeRow{label: label, uuid: leaf.uuid})
	}
	return rows
}
