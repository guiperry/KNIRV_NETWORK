package transformer

import (
	"context"
	"fmt"

	gpt "knirvmodels/pkg/hands/gpt"
)

type Stage1Result struct {
	WASMType WASMType
	Raw      interface{}
}

type Stage2Result struct {
	PolicyPrinciples   []PolicyPrinciple
	ErrorClass         ErrorClass
	CoreTechniques     []CoreTechnique
	PatchScope         PatchScope
	AffectedComponents []string
	Grounding          *AttestationResult
}

type Stage3Result struct {
	Sketch    string
	Rationale string
	Grounding *AttestationResult
}

type Stage4Result struct {
	Source   string
	WASMType WASMType
}

type PolicyPrinciple struct {
	Name        string
	Description string
	Priority    int
}

type ErrorClass struct {
	Name     string
	Category string
}

type CoreTechnique struct {
	Name          string
	Applicability float32
}

type PatchScope struct {
	Severity string
	Urgency  string
}

func (s *HEARTService) runPipeline(ctx context.Context, wasmType WASMType, inquiry interface{}, priorFailures []string) (*Stage4Result, *Stage3Result, error) {
	s1 := s.stage1(wasmType, inquiry)
	s2, err := s.stage2(ctx, s1, priorFailures)
	if err != nil {
		return nil, nil, err
	}
	s3, err := s.stage3(ctx, s1, s2)
	if err != nil {
		return nil, nil, err
	}
	s4, err := s.stage4(ctx, s1, s2, s3)
	if err != nil {
		return nil, s3, err
	}
	return s4, s3, nil
}

func (s *HEARTService) stage1(wasmType WASMType, inquiry interface{}) Stage1Result {
	return Stage1Result{WASMType: wasmType, Raw: inquiry}
}

func (s *HEARTService) stage2(ctx context.Context, s1 Stage1Result, priorFailures []string) (*Stage2Result, error) {
	// Use GPT + embeddings when available, otherwise fall back to heuristics
	if s.engine != nil && s.tokenizer != nil {
		return s.stage2GPT(ctx, s1, priorFailures)
	}
	switch s1.WASMType {
	case WASMTypeRule:
		return &Stage2Result{PolicyPrinciples: []PolicyPrinciple{{Name: "Default Policy", Description: "Default policy principle", Priority: 1}}}, nil
	case WASMTypeResolution:
		return &Stage2Result{ErrorClass: ErrorClass{Name: "GenericError", Category: "general"}, CoreTechniques: []CoreTechnique{{Name: "Retry", Applicability: 0.5}}}, nil
	case WASMTypePatch:
		return &Stage2Result{PatchScope: PatchScope{Severity: "medium", Urgency: "normal"}, AffectedComponents: []string{"system"}}, nil
	}
	return nil, fmt.Errorf("unknown wasm type")
}

func (s *HEARTService) stage2GPT(ctx context.Context, s1 Stage1Result, priorFailures []string) (*Stage2Result, error) {
	prompt := s.buildStage2Prompt(s1, priorFailures)
	tokens := s.tokenizer.Encode(prompt)

	logits, err := s.runGorgoniteInference(tokens)
	if err != nil {
		return nil, fmt.Errorf("stage2 GPT inference: %w", err)
	}

	result, err := s.parseStage2Result(logits, s1.WASMType)
	if err != nil {
		return nil, err
	}
	result.Grounding = s.groundLMProposal(tokens, logits)
	return result, nil
}

func (s *HEARTService) buildStage2Prompt(s1 Stage1Result, priorFailures []string) string {
	base := fmt.Sprintf("wasm_type:%s", s1.WASMType)
	switch inq := s1.Raw.(type) {
	case PolicyBadgeInquiry:
		base += fmt.Sprintf(" name:%s badge_type:%s", inq.Name, inq.BadgeType)
	case DVEErrorInquiry:
		base += fmt.Sprintf(" error_type:%s message:%s", inq.ErrorType, inq.ErrorMessage)
	case SystemPatchInquiry:
		base += fmt.Sprintf(" component:%s error_code:%s", inq.ComponentID, inq.ErrorCode)
	}
	for _, f := range priorFailures {
		base += fmt.Sprintf(" prior_failure:%s", f)
	}
	return base
}

// ---- TG0-G6b r2: schema-constrained stage-2 decisions --------------------
//
// The percent-100 bucket logic (a single truncated float logit taken mod 100
// and every use of that bucket) is DELETED. Stage-2 decisions are now produced
// by the Go-side schema-constrained sampler (pkg/hands/gpt: Schema token masks
// for enums and numeric ranges) applied to the FULL logits distribution. This
// is the change three_layer_inference.md:649 calls for: "the bucket logic
// removed only when the constrained sampler replaces it".
//
// r2 fixes t9's REVISE. In r1 the two principle priorities (and the two
// technique applicabilities) were each sampled from the SAME mask with the
// same deterministic ArgmaxMasked, so p1==p2 and appA==appB ALWAYS — the
// decision collapsed from two distinct values to one. g6bDistinct restores a
// deterministic, DISTINCT derivation: the second field is the argmax with the
// first token EXCLUDED from the mask (the second-highest allowed logit), so the
// pair differs whenever the schema allows two distinct tokens.
// g6bSample/g6bDistinct also PROPAGATE ArgmaxMasked errors through
// parseStage2Result instead of silently returning token 0 (t9 §5.1).

// g6bEnumSchema enumerates n discrete token IDs 0..n-1 (an enum field).
func g6bEnumSchema(n int) gpt.Schema {
	ids := make([]int, n)
	for i := range ids {
		ids[i] = i
	}
	return gpt.Schema{Enums: ids}
}

// g6bRangeSchema is an inclusive numeric token range [lo,hi].
func g6bRangeSchema(lo, hi int) gpt.Schema {
	return gpt.Schema{Ranges: []gpt.NumericRange{{Min: lo, Max: hi}}}
}

// g6bSample deterministically returns the highest-logit schema-valid token.
// Unlike the old bucket it reads every logit, never truncates a float to an
// int, and can never yield an out-of-schema token or a negative array index.
// Errors are PROPAGATED (never converted to a silent token 0).
func g6bSample(logits []float32, schema gpt.Schema) (int, error) {
	tok, err := gpt.ArgmaxMasked(logits, schema.TokenMask(len(logits)))
	if err != nil {
		return 0, fmt.Errorf("g6bSample: %w", err)
	}
	return tok, nil
}

// g6bDistinct deterministically returns two DISTINCT schema-valid tokens.
// first is the highest allowed logit; second is the highest allowed logit with
// `first` removed from the mask (the deterministic "second pick"). Both reads
// use the FULL logits distribution. This is the r2 fix for t9 §4: the old
// bucket produced two different values (bucket%10 and (bucket+3)%10;
// bucket/100 and (bucket+20)%100/100), whereas r1's "same mask twice"
// collapsed them to one value. When a schema allows only ONE token (e.g. a
// vocab of 1) the pair cannot differ, so second==first (handled by an
// explicit allowed-token count, not by hiding an error).
func g6bDistinct(logits []float32, schema gpt.Schema) (int, int, error) {
	mask := schema.TokenMask(len(logits))
	first, err := gpt.ArgmaxMasked(logits, mask)
	if err != nil {
		return 0, 0, fmt.Errorf("g6bDistinct: first pick: %w", err)
	}
	n := 0
	for _, ok := range mask {
		if ok {
			n++
		}
	}
	if n < 2 {
		return first, first, nil
	}
	secondMask := append([]bool(nil), mask...)
	secondMask[first] = false
	second, err := gpt.ArgmaxMasked(logits, secondMask)
	if err != nil {
		return 0, 0, fmt.Errorf("g6bDistinct: second pick: %w", err)
	}
	return first, second, nil
}

// g6bClamp maps a sampled token ID into [0,n) for enum indexing.
func g6bClamp(t, n int) int {
	if n <= 0 {
		return 0
	}
	if t < 0 {
		return 0
	}
	if t >= n {
		return n - 1
	}
	return t
}

// g6bApplicability maps a numeric-range token ID into the [0,1] applicability
// range.
func g6bApplicability(t int) float32 {
	if t > 99 {
		t = 99
	}
	if t < 0 {
		t = 0
	}
	return float32(t) / 100.0
}

func (s *HEARTService) parseStage2Result(logits []float32, wasmType WASMType) (*Stage2Result, error) {
	// TG0-G6b r2: decisions come from schema-constrained token masks, not from
	// the old truncating percent-100 bucket. Every field below is in-schema.
	if len(logits) == 0 {
		return nil, fmt.Errorf("parseStage2Result: empty logits")
	}
	enum4 := g6bEnumSchema(4)
	enum3 := g6bEnumSchema(3)
	range09 := g6bRangeSchema(0, 9)
	range099 := g6bRangeSchema(0, 99)
	range02 := g6bRangeSchema(0, 2)

	switch wasmType {
	case WASMTypeRule:
		p1, p2, err := g6bDistinct(logits, range09)
		if err != nil {
			return nil, err
		}
		principles := []PolicyPrinciple{
			{Name: "Safety Guardrail", Description: "Ensure system safety", Priority: g6bClamp(p1, 10)},
			{Name: "Data Integrity", Description: "Maintain data consistency", Priority: g6bClamp(p2, 10)},
		}
		return &Stage2Result{PolicyPrinciples: principles}, nil

	case WASMTypeResolution:
		digit, err := g6bSample(logits, range09)
		if err != nil {
			return nil, err
		}
		cat, err := g6bSample(logits, enum4)
		if err != nil {
			return nil, err
		}
		appA, appB, err := g6bDistinct(logits, range099)
		if err != nil {
			return nil, err
		}
		errorClass := ErrorClass{
			Name:     fmt.Sprintf("Error%d", g6bClamp(digit, 10)),
			Category: []string{"network", "type", "inference", "system"}[g6bClamp(cat, 4)],
		}
		techniques := []CoreTechnique{
			{Name: "Retry with Backoff", Applicability: g6bApplicability(appA)},
			{Name: "Circuit Breaker", Applicability: g6bApplicability(appB)},
		}
		return &Stage2Result{ErrorClass: errorClass, CoreTechniques: techniques}, nil

	case WASMTypePatch:
		sev, err := g6bSample(logits, enum4)
		if err != nil {
			return nil, err
		}
		urg, err := g6bSample(logits, enum3)
		if err != nil {
			return nil, err
		}
		cnt, err := g6bSample(logits, range02)
		if err != nil {
			return nil, err
		}
		severity := []string{"low", "medium", "high", "critical"}[g6bClamp(sev, 4)]
		urgency := []string{"normal", "high", "immediate"}[g6bClamp(urg, 3)]
		n := g6bClamp(cnt, 3) + 1
		return &Stage2Result{
			PatchScope:         PatchScope{Severity: severity, Urgency: urgency},
			AffectedComponents: []string{"system", "network", "storage"}[:n],
		}, nil
	}
	return nil, fmt.Errorf("unknown wasm type")
}

func (s *HEARTService) stage3(ctx context.Context, s1 Stage1Result, s2 *Stage2Result) (*Stage3Result, error) {
	if s.engine != nil && s.tokenizer != nil {
		return s.stage3GPT(ctx, s1, s2)
	}
	return &Stage3Result{
		Sketch:    "Generated via Gorgonite pipeline",
		Rationale: "Stage 3 decision sketch",
	}, nil
}

func (s *HEARTService) stage3GPT(ctx context.Context, s1 Stage1Result, s2 *Stage2Result) (*Stage3Result, error) {
	prompt := s.buildStage3Prompt(s1, s2)
	tokens := s.tokenizer.Encode(prompt)

	logits, err := s.runGorgoniteInference(tokens)
	if err != nil {
		return nil, fmt.Errorf("stage3 GPT inference: %w", err)
	}

	sketch := s.generateSketchFromLogits(logits, s1.WASMType)
	rationale := fmt.Sprintf("GPT decision for %s based on %d policy principles", s1.WASMType, len(s2.PolicyPrinciples)+len(s2.CoreTechniques))

	if s2.Grounding != nil {
		if s2.Grounding.Hit {
			rationale += "; assertion grounded by mined PoW witness"
		} else {
			rationale += "; assertion not yet witnessed (low confidence; queued for mining)"
		}
	}
	return &Stage3Result{Sketch: sketch, Rationale: rationale, Grounding: s2.Grounding}, nil
}

func (s *HEARTService) buildStage3Prompt(s1 Stage1Result, s2 *Stage2Result) string {
	prompt := fmt.Sprintf("wasm_type:%s stage:3", s1.WASMType)
	for _, p := range s2.PolicyPrinciples {
		prompt += fmt.Sprintf(" principle:%s(priority:%d)", p.Name, p.Priority)
	}
	if s2.ErrorClass.Name != "" {
		prompt += fmt.Sprintf(" error_class:%s category:%s", s2.ErrorClass.Name, s2.ErrorClass.Category)
	}
	for _, t := range s2.CoreTechniques {
		prompt += fmt.Sprintf(" technique:%s(applicability:%.2f)", t.Name, t.Applicability)
	}
	return prompt
}

func (s *HEARTService) generateSketchFromLogits(logits []float32, wasmType WASMType) string {
	hash := 0
	for i, v := range logits {
		hash += int(v) * (i + 1)
	}
	return fmt.Sprintf("sketch_%s_%x", wasmType, hash%0xffff)
}

func (s *HEARTService) stage4(ctx context.Context, s1 Stage1Result, s2 *Stage2Result, s3 *Stage3Result) (*Stage4Result, error) {
	if s.engine != nil && s.tokenizer != nil {
		return s.stage4GPT(ctx, s1, s2, s3)
	}
	source := generateTinyGoSource(s1.WASMType, s2)
	return &Stage4Result{Source: source, WASMType: s1.WASMType}, nil
}

func (s *HEARTService) stage4GPT(ctx context.Context, s1 Stage1Result, s2 *Stage2Result, s3 *Stage3Result) (*Stage4Result, error) {
	prompt := s.buildStage4Prompt(s1, s2, s3)
	tokens := s.tokenizer.Encode(prompt)

	logits, err := s.runGorgoniteInference(tokens)
	if err != nil {
		return nil, fmt.Errorf("stage4 GPT inference: %w", err)
	}

	source := s.generateWASMSourceFromLogits(logits, s1.WASMType, s2, s3)
	return &Stage4Result{Source: source, WASMType: s1.WASMType}, nil
}

func (s *HEARTService) buildStage4Prompt(s1 Stage1Result, s2 *Stage2Result, s3 *Stage3Result) string {
	prompt := fmt.Sprintf("wasm_type:%s stage:4 action:generate_source", s1.WASMType)
	prompt += fmt.Sprintf(" sketch:%s", s3.Sketch)
	prompt += fmt.Sprintf(" rationale:%s", s3.Rationale)

	for _, p := range s2.PolicyPrinciples {
		prompt += fmt.Sprintf(" policy:%s", p.Name)
	}
	if s2.ErrorClass.Name != "" {
		prompt += fmt.Sprintf(" error_class:%s", s2.ErrorClass.Name)
	}
	for _, t := range s2.CoreTechniques {
		prompt += fmt.Sprintf(" technique:%s", t.Name)
	}
	return prompt
}

func (s *HEARTService) generateWASMSourceFromLogits(logits []float32, wasmType WASMType, s2 *Stage2Result, s3 *Stage3Result) string {
	// Hash the logits to create a deterministic but varied source
	hash := 0
	for i, v := range logits {
		hash += int(v) * (i + 1)
	}

	basePkg := `package main

import "unsafe"

// Generated by Gorgonite Transformer
// Hash: %x
`
	switch wasmType {
	case WASMTypeRule:
		return fmt.Sprintf(basePkg+`
//export GuardrailClass
func GuardrailClass() uint32 { return %d }

func main() {}
`, hash%0xffff, hash%10)

	case WASMTypeResolution:
		errorCode := hash % 10
		return fmt.Sprintf(basePkg+`
//export ErrorClass
func ErrorClass() uint32 { return %d }

func resolveError() bool { return true }

func main() {}
`, hash%0xffff, errorCode)

	case WASMTypePatch:
		return fmt.Sprintf(basePkg+`
//export PatchScope
func PatchScope() uint32 { return %d }

var patchApplied bool

func applyPatch() bool { patchApplied = true; return true }

func main() {}
`, hash%0xffff, hash%4)
	}
	return fmt.Sprintf(basePkg+`
func main() {}
`, hash%0xffff)
}

func generateTinyGoSource(wasmType WASMType, s2 *Stage2Result) string {
	switch wasmType {
	case WASMTypeRule:
		return `package main

//export GuardrailClass
func GuardrailClass() uint32 { return 0 }

func main() {}
`
	case WASMTypeResolution:
		return `package main

//export ErrorClass
func ErrorClass() uint32 { return 0 }

func main() {}
`
	case WASMTypePatch:
		return `package main

//export PatchScope
func PatchScope() uint32 { return 0 }

func main() {}
`
	}
	return ""
}
