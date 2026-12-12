package locator

// OwnerVisibleErrorNodes returns the error nodes a reader acting for the Cortex
// owner may see: every public node, plus each private node whose visibility
// sidecar records owner as its owner (artificial_identity_pivot.md 15.1).
//
// It fails closed. An owner that is empty or does not match cortexOwnerPattern
// reads public nodes only. A node with no sidecar is private with no owner, so
// it never matches any owner (Q413). A sidecar read failure hides the node. The
// caller must have authenticated owner; this method only applies the scope.
func (nrv *LocatorSystem) OwnerVisibleErrorNodes(owner string) []*ErrorNode {
	if owner == "" || !cortexOwnerPattern.MatchString(owner) {
		return nrv.VisibleErrorNodes(ReadGrant{})
	}
	nrv.errorsMutex.Lock()
	defer nrv.errorsMutex.Unlock()
	out := make([]*ErrorNode, 0, len(nrv.errorNodes))
	for id, node := range nrv.errorNodes {
		vis, nodeOwner, err := nrv.effectiveVisibilityLocked(id)
		if err != nil {
			continue
		}
		if vis == VisibilityPublic || (nodeOwner != "" && nodeOwner == owner) {
			out = append(out, node)
		}
	}
	return out
}
