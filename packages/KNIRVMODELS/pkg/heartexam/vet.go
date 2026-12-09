package heartexam

import (
	"fmt"
	"strings"
)

// DroppedItem records why a candidate was dropped during vetting.
type DroppedItem struct {
	Item   Item
	Reason string
}

// VetResult is the output of deterministic vetting.
type VetResult struct {
	Kept    []Item
	Dropped []DroppedItem
}

// Vet applies the deterministic checks from §3.6.5 ("Items that fail are
// dropped, not repaired"): schema validity of the expected answer, and the
// R-5 contamination check against training records. Qwen self-consistency and
// the ~10% human spot-check are GPU/owner-gated and intentionally not run
// here (see interfaces.go); they are clean seams, not silently skipped.
func Vet(candidates []Item, check *ContaminationChecker) VetResult {
	out := VetResult{}
	for _, it := range candidates {
		if err := validateItem(it); err != nil {
			out.Dropped = append(out.Dropped, DroppedItem{Item: it, Reason: err.Error()})
			continue
		}
		if check != nil {
			r := check.Check(it.Input)
			if r.Contaminated {
				out.Dropped = append(out.Dropped, DroppedItem{
					Item:   it,
					Reason: fmt.Sprintf("%v (record %s, overlap %.3f)", ErrContaminated, r.RecordID, r.MaxOverlap),
				})
				continue
			}
		}
		out.Kept = append(out.Kept, it)
	}
	return out
}

// validateItem checks the deterministic schema of an item's expected answer.
func validateItem(it Item) error {
	if it.ID == "" {
		return fmt.Errorf("empty item id")
	}
	if strings.TrimSpace(it.Input) == "" {
		return fmt.Errorf("item %s: empty input", it.ID)
	}
	if it.Stage == "" {
		return fmt.Errorf("item %s: empty stage", it.ID)
	}
	if len(it.Specs) == 0 {
		return fmt.Errorf("item %s: no grading specs", it.ID)
	}
	for _, s := range it.Specs {
		if s.Name == "" {
			return fmt.Errorf("item %s: field spec with empty name", it.ID)
		}
		v, ok := it.Expected[s.Name]
		if !ok {
			if s.Required {
				return fmt.Errorf("item %s: missing required field %q", it.ID, s.Name)
			}
			continue
		}
		switch s.Kind {
		case KindEnum:
			str, ok := v.(string)
			if !ok {
				return fmt.Errorf("item %s: field %q is not an enum string", it.ID, s.Name)
			}
			if !contains(s.Allowed, str) {
				return fmt.Errorf("item %s: field %q value %q not in enum", it.ID, s.Name, str)
			}
		case KindNumber:
			if _, ok := toFloat(v); !ok {
				return fmt.Errorf("item %s: field %q is not numeric", it.ID, s.Name)
			}
		}
	}
	return nil
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}
