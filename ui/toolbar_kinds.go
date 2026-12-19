//go:build js

package main

import (
	"github.com/lawzava/schematic/ui/chromemodel"
	"sort"
)

func sortedKinds(kinds map[string]chromemodel.Kind) []chromemodel.Kind {
	out := make([]chromemodel.Kind, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
