package locator

import "sort"

// Alert matching over error nodes (Story 5 of artificial_identity_pivot.md).
//
// This is the exact and field-level matcher only. It compares strings and
// nothing else: no embeddings, no similarity, no ranking beyond ID order.
// Semantic matching is a later step.
//
// Fail-closed rules:
//   - A query with neither a key nor fields matches nothing.
//   - A field name that is not in alertFieldAccessors matches nothing.
//   - An empty query value matches nothing, so a node whose field is missing
//     (empty string) is never matched by an empty value.

// AlertQuery describes an alert to match against error nodes. When both parts
// are set, a node must satisfy both.
type AlertQuery struct {
	// Key is an exact ErrorNode ID. Empty means the key is not constrained.
	Key string
	// Fields maps a snake_case ErrorNode field name to the exact value it must
	// equal. Every entry must hold. Empty means no field is constrained.
	Fields map[string]string
}

// alertFieldAccessors lists the ErrorNode fields a query may name. Names match
// the protobuf JSON names used on the wire.
var alertFieldAccessors = map[string]func(*ErrorNode) string{
	"error_type":      func(n *ErrorNode) string { return n.ErrorType },
	"error_signature": func(n *ErrorNode) string { return n.ErrorSignature },
	"description":     func(n *ErrorNode) string { return n.Description },
	"domain":          func(n *ErrorNode) string { return n.Domain },
	"model_origin":    func(n *ErrorNode) string { return n.ModelOrigin },
	"resolved_by":     func(n *ErrorNode) string { return n.ResolvedBy },
}

// MatchAlertNodes returns the nodes in nodes that satisfy q, sorted by ID.
// Nil nodes are skipped. The input slice is not modified.
func MatchAlertNodes(nodes []*ErrorNode, q AlertQuery) []*ErrorNode {
	if q.Key == "" && len(q.Fields) == 0 {
		return nil
	}
	for name, value := range q.Fields {
		if _, ok := alertFieldAccessors[name]; !ok || value == "" {
			return nil
		}
	}

	var matched []*ErrorNode
	for _, node := range nodes {
		if node == nil {
			continue
		}
		if q.Key != "" && node.Id != q.Key {
			continue
		}
		ok := true
		for name, value := range q.Fields {
			if alertFieldAccessors[name](node) != value {
				ok = false
				break
			}
		}
		if ok {
			matched = append(matched, node)
		}
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].Id < matched[j].Id })
	return matched
}

// MatchAlert runs q against the error nodes currently held by the system.
func (nrv *LocatorSystem) MatchAlert(q AlertQuery) []*ErrorNode {
	return MatchAlertNodes(nrv.GetAllErrorNodes(), q)
}
