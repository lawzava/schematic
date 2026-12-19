package main

import "github.com/lawzava/schematic/ui/form"

// itemStartsOpen says whether a list item the person has not opened or
// closed starts expanded (issue #126): every item of a short list; an item
// the list did not have when it was last shown (seen is that count, -1 when
// the list was not shown yet), so a table just added shows its Add column
// button; and an item with an empty list inside it, like a table without
// columns, which is incomplete until that list gets an item.
func itemStartsOpen(list, it *form.Node, seen int) bool {
	switch {
	case len(list.Children) <= 3:
		return true
	case seen >= 0 && it.Index >= seen:
		return true
	}
	return hasEmptyList(it)
}

func hasEmptyList(n *form.Node) bool {
	for _, ch := range n.Children {
		if ch.Type == form.NList && len(ch.Children) == 0 {
			return true
		}
		if ch.Type != form.NList && hasEmptyList(ch) {
			return true
		}
	}
	return false
}
