package searcher

import "github.com/OpenListTeam/OpenList/v4/internal/model"

// DiffNames preserves the original order and duplicates on each side. The map
// only holds indexed names. Its value records presence in the new listing.
func DiffNames(indexed []string, objs []model.Obj) (removed []string, added []model.Obj) {
	seen := make(map[string]bool, len(indexed))
	for _, name := range indexed {
		seen[name] = false
	}
	for _, obj := range objs {
		name := obj.GetName()
		if _, ok := seen[name]; ok {
			seen[name] = true
		} else {
			added = append(added, obj)
		}
	}
	for _, name := range indexed {
		if !seen[name] {
			removed = append(removed, name)
		}
	}
	return removed, added
}
