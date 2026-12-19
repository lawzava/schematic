package main

import (
	"testing"

	"github.com/lawzava/schematic/ui/form"
)

func table(i, columns int) *form.Node {
	cols := &form.Node{Type: form.NList, Key: "config:/tables/x/columns"}
	for c := 0; c < columns; c++ {
		cols.Children = append(cols.Children, &form.Node{Type: form.NItem, Index: c})
	}
	return &form.Node{Type: form.NItem, Index: i, Children: []*form.Node{{Type: form.NScalar}, cols}}
}

// Issue #126: a new table appeared collapsed in the inspector, hiding its Add
// column button. A short list opens every item; in a longer one an item the
// list did not have before, and an item with an empty list inside (a table
// without columns), still start expanded.
func TestItemStartsOpen(t *testing.T) {
	short := &form.Node{Type: form.NList, Children: []*form.Node{table(0, 1), table(1, 1)}}
	if !itemStartsOpen(short, short.Children[1], -1) {
		t.Fatal("an item of a short list starts closed")
	}
	long := &form.Node{Type: form.NList}
	for i := 0; i < 5; i++ {
		long.Children = append(long.Children, table(i, 2))
	}
	if itemStartsOpen(long, long.Children[2], -1) {
		t.Fatal("a complete item of a long list shown for the first time starts open")
	}
	if !itemStartsOpen(long, long.Children[4], 4) {
		t.Fatal("the item added since the list was last shown starts closed")
	}
	if itemStartsOpen(long, long.Children[3], 4) {
		t.Fatal("an item the list had before starts open")
	}
	long.Children[1] = table(1, 0)
	if !itemStartsOpen(long, long.Children[1], -1) {
		t.Fatal("a table without columns starts closed")
	}
}
