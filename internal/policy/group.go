package policy

import (
	"slices"

	"github.com/CryptoLabInc/rune-mcp/internal/domain"
)

const (
	GroupLabelNewer = "possibly same matter, newer"
	GroupLabelOlder = "possibly same matter, older"
)

// GroupSameMatter links results whose vectors have cosine >= tau, directly or
// through other results, into groups. Each group is reordered newest first
// within the positions its members already hold; results are never added or
// removed. vecs[i] belongs to hits[i]; a missing vector leaves the result
// ungrouped. Groups are numbered from 1 by their first position.
func GroupSameMatter(hits []domain.SearchHit, vecs [][]float32, tau float64) ([]domain.SearchHit, int) {
	n := len(hits)
	root := make([]int, n)
	for i := range root {
		root[i] = i
	}
	find := func(i int) int {
		for root[i] != i {
			root[i] = root[root[i]]
			i = root[i]
		}
		return i
	}
	vec := func(i int) []float32 {
		if i < len(vecs) {
			return vecs[i]
		}
		return nil
	}
	for i := range n {
		if len(vec(i)) == 0 {
			continue
		}
		for j := i + 1; j < n; j++ {
			if len(vec(j)) > 0 && Cosine(vec(i), vec(j)) >= tau {
				a, b := find(i), find(j)
				root[max(a, b)] = min(a, b)
			}
		}
	}
	members := make(map[int][]int)
	for i := range n {
		r := find(i)
		members[r] = append(members[r], i)
	}
	out := slices.Clone(hits)
	groups := 0
	for first := range n {
		positions := members[first]
		if len(positions) < 2 {
			continue
		}
		groups++
		byTime := slices.Clone(positions)
		slices.SortStableFunc(byTime, func(a, b int) int {
			return hits[b].Timestamp.Compare(hits[a].Timestamp)
		})
		for k, p := range positions {
			h := hits[byTime[k]]
			h.Group = groups
			h.GroupLabel = GroupLabelOlder
			if k == 0 {
				h.GroupLabel = GroupLabelNewer
			}
			out[p] = h
		}
	}
	return out, groups
}
