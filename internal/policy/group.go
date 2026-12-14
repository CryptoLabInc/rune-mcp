package policy

import (
	"slices"
	"time"

	"github.com/CryptoLabInc/rune-mcp/internal/domain"
)

const (
	GroupLabelNewer = "possibly same matter, newer"
	GroupLabelOlder = "possibly same matter, older"
)

// GroupClockSkew is how far past now a record time may lie and still count
// as a usable time for ordering a group.
const GroupClockSkew = 5 * time.Minute

// GroupSameMatter links results whose vectors have cosine >= tau, directly or
// through other results, into groups; results are never added or removed.
// vecs[i] belongs to hits[i]; a missing vector leaves the result ungrouped.
// Groups are numbered from 1 by their first position.
//
// Record times are writer-claimed, so a group is reordered newest first
// (within the positions its members already hold) only when every member has
// a usable time: set and not later than now + GroupClockSkew. It is labelled
// newer/older only when, in addition, one member is strictly newest.
// Otherwise the group keeps rank order and its members carry Group but no
// GroupLabel.
func GroupSameMatter(hits []domain.SearchHit, vecs [][]float32, tau float64, now time.Time) ([]domain.SearchHit, int) {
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
		usable := true
		for _, p := range positions {
			ts := hits[p].Timestamp
			if ts.IsZero() || ts.After(now.Add(GroupClockSkew)) {
				usable = false
				break
			}
		}
		if !usable {
			for _, p := range positions {
				out[p].Group = groups
			}
			continue
		}
		byTime := slices.Clone(positions)
		slices.SortStableFunc(byTime, func(a, b int) int {
			return hits[b].Timestamp.Compare(hits[a].Timestamp)
		})
		labelled := hits[byTime[0]].Timestamp.After(hits[byTime[1]].Timestamp)
		for k, p := range positions {
			h := hits[byTime[k]]
			h.Group = groups
			if labelled {
				h.GroupLabel = GroupLabelOlder
				if k == 0 {
					h.GroupLabel = GroupLabelNewer
				}
			}
			out[p] = h
		}
	}
	return out, groups
}
