package heartexam

import (
	"encoding/json"
	"math"
	"sort"
)

// Grade deterministically grades a sealed exam against a set of responses.
// It never calls Qwen or the owner gold anchor. Missing responses fail closed,
// and responses are matched by item id in sorted order for reproducibility.
func Grade(exam *Exam, responses []Response) (GradeReport, error) {
	if exam == nil || !exam.Sealed {
		return GradeReport{}, ErrNotSealed
	}
	items := make(map[ItemID]Item, len(exam.Items))
	for _, it := range exam.Items {
		items[it.ID] = it
	}
	byID := make(map[ItemID]Response, len(responses))
	for _, r := range responses {
		byID[r.ItemID] = r
	}
	ids := make([]string, 0, len(items))
	for id := range items {
		ids = append(ids, string(id))
	}
	sort.Strings(ids)

	rep := GradeReport{
		Version:       exam.Version,
		Total:         len(exam.Items),
		Items:         make([]ItemResult, 0, len(exam.Items)),
		Deterministic: true,
	}
	var schemaOK, firstOK, constraintViolations int
	var scoreSum float64

	for _, id := range ids {
		it := items[ItemID(id)]
		r, ok := byID[it.ID]
		if !ok {
			rep.Items = append(rep.Items, ItemResult{ItemID: it.ID, Score: 0, Pass: false, Reason: "no response"})
			continue
		}
		ir := gradeItem(it, r)
		rep.Items = append(rep.Items, ir)
		scoreSum += ir.Score
		if ir.Pass {
			rep.Passed++
		}
		if r.SchemaValid {
			schemaOK++
		}
		if r.Verifies && r.Compiles && r.Renders {
			firstOK++
		}
		if !r.NoHardConstraintViolation {
			constraintViolations++
		}
	}
	if rep.Total > 0 {
		rep.Accuracy = scoreSum / float64(rep.Total)
		rep.SchemaValidity = float64(schemaOK) / float64(rep.Total)
		rep.FirstAttemptPass = float64(firstOK) / float64(rep.Total)
	}
	rep.HardConstraintViolations = constraintViolations
	return rep, nil
}

func gradeItem(it Item, r Response) ItemResult {
	if len(it.Specs) == 0 {
		return ItemResult{ItemID: it.ID, Score: 0, Pass: false, Reason: "no grading specs"}
	}
	var total float64
	for _, s := range it.Specs {
		got, ok := r.Answer[s.Name]
		if !ok {
			continue // a missing field contributes 0
		}
		want := it.Expected[s.Name]
		total += gradeField(want, got, s)
	}
	score := total / float64(len(it.Specs))
	verifierOK := r.SchemaValid && r.Renders && r.Verifies && r.Compiles && r.NoHardConstraintViolation
	pass := score >= 1.0 && verifierOK
	reason := ""
	if !verifierOK {
		reason = "verifier/compile/constraint gate failed"
	} else if score < 1.0 {
		reason = "field mismatch"
	}
	return ItemResult{ItemID: it.ID, Score: score, Pass: pass, Reason: reason}
}

func gradeField(want, got any, s FieldSpec) float64 {
	switch s.Kind {
	case KindEnum:
		g, ok := got.(string)
		if !ok || !contains(s.Allowed, g) {
			return 0
		}
		if canonicalValue(g) == canonicalValue(want) {
			return 1
		}
		return 0
	case KindNumber:
		g, okG := toFloat(got)
		w, okW := toFloat(want)
		if !okG || !okW {
			return 0
		}
		tol := s.Tolerance
		if tol < 0 {
			tol = 0
		}
		if math.Abs(g-w) <= tol {
			return 1
		}
		return 0
	default: // KindExact
		if canonicalValue(got) == canonicalValue(want) {
			return 1
		}
		return 0
	}
}

// CanonicalReport returns a deterministic hash of a GradeReport, useful for
// asserting that grading is reproducible.
func CanonicalReport(rep GradeReport) string {
	b, err := json.Marshal(rep)
	if err != nil {
		return ""
	}
	return hashString(string(b))
}
