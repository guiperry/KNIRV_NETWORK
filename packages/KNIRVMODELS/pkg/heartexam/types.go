// Package heartexam implements the GPU-free half of the HEART exam pipeline
// (three_layer_inference.md §3.6.4-3.6.7, PREP12-01): exam authoring, vetting,
// grading, the per-stage promotion state machine, sealed exam subsets,
// contamination checking and deterministic grading.
//
// The parts that require a GPU or the owner are deliberately left as clean
// interfaces/stubs (see interfaces.go): Qwen item generation (heart.exam.author)
// and the owner-labelled human gold anchor (D4). Deterministic grading runs on
// synthetic or pre-authored items with no external calls.
package heartexam

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
)

// Stage identifies the HEART stage an exam belongs to.
type Stage string

// ItemID is a stable identifier for an exam item.
type ItemID string

// Answer maps a field name to a JSON-representable scalar (string, float64,
// bool, int/int64, or []string). Canonical JSON is used for equality and
// hashing so grading stays deterministic.
type Answer map[string]any

// FieldKind selects the deterministic grading rule for a field.
type FieldKind int

const (
	// KindExact compares canonical values for strict equality.
	KindExact FieldKind = iota
	// KindEnum requires the value to be a member of Allowed and to equal the
	// expected value.
	KindEnum
	// KindNumber accepts an absolute difference within Tolerance.
	KindNumber
)

// FieldSpec describes how one answer field is graded.
type FieldSpec struct {
	Name      string
	Kind      FieldKind
	Allowed   []string
	Tolerance float64
	Required  bool
}

// Item is one exam item: an inquiry, its expected structured answer, and the
// deterministic grading specs for that answer.
type Item struct {
	ID        ItemID
	Stage     Stage
	Family    string
	Input     string
	Expected  Answer
	Rationale string
	Specs     []FieldSpec
}

// Response is a candidate model's answer to one sealed item. The verifier,
// render, compile and constraint flags are produced by the Go-side
// deterministic verifier/compile gate (not by Qwen).
type Response struct {
	ItemID                    ItemID
	Answer                    Answer
	SchemaValid               bool
	Renders                   bool
	Verifies                  bool
	Compiles                  bool
	NoHardConstraintViolation bool
}

// ItemResult is the deterministic grade for one item.
type ItemResult struct {
	ItemID ItemID
	Score  float64
	Pass   bool
	Reason string
}

// GradeReport is the deterministic grade for a whole sealed exam.
type GradeReport struct {
	Version                  string
	Total                    int
	Passed                   int
	Accuracy                 float64
	SchemaValidity           float64
	FirstAttemptPass         float64
	HardConstraintViolations int
	Items                    []ItemResult
	Deterministic            bool
}

// Exam is a sealed exam version. Items is the sealed final subset (>= 200 by
// default): the candidate pool is discarded at seal time so the sealed items
// are not exposed to anyone tuning the training. Version is the content hash.
type Exam struct {
	Stage   Stage
	Version string
	Attempt int
	Items   []Item
	Sealed  bool
}

// canonicalValue renders a value to its deterministic JSON form.
func canonicalValue(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("<unrenderable:%T>", v)
	}
	return string(b)
}

// hashString returns the hex SHA-256 of s.
func hashString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// contentHash is the exam version id: SHA-256 over the canonical (stage,
// attempt, sorted items) representation. The attempt nonce guarantees a new
// version per promotion attempt (§3.6.5 "no retesting the same questions").
func contentHash(stage Stage, attempt int, items []Item) string {
	sorted := append([]Item(nil), items...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	type canon struct {
		Stage   Stage  `json:"stage"`
		Attempt int    `json:"attempt"`
		Items   []Item `json:"items"`
	}
	b, err := json.Marshal(canon{Stage: stage, Attempt: attempt, Items: sorted})
	if err != nil {
		return hashString(fmt.Sprintf("%s|%d|marshal-error", stage, attempt))
	}
	return hashString(string(b))
}

// toFloat normalises the numeric scalar types an Answer may carry.
func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	default:
		return 0, false
	}
}
