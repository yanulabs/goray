package tools

import "github.com/yanulabs/goray/internal/index"

// partialIndexInfo combines the live status marker with the index snapshot so
// tools keep reporting a partial result while a rebuild is in flight or when a
// caller supplies only one of the two.
func (t *toolset) partialIndexInfo(idx *index.Index) (bool, []string) {
	status := t.src.Status()
	partial := status.Partial || status.IndexState == index.StatePartial
	excluded := status.ExcludedPackages
	if idx != nil {
		partial = partial || idx.Partial || len(idx.ExcludedPackages) > 0
		if len(idx.ExcludedPackages) > 0 {
			excluded = idx.ExcludedPackages
		}
	}
	return partial, nonNil(append([]string{}, excluded...))
}
