package heartexam

import "errors"

var (
	// ErrGPUGated: Qwen item generation needs a GPU inference job (out of scope).
	ErrGPUGated = errors.New("heartexam: Qwen item generation (heart.exam.author) is GPU/owner-gated and unavailable")
	// ErrOwnerGated: the human gold anchor is owner-labelled via the CLI (out of scope).
	ErrOwnerGated        = errors.New("heartexam: owner gold anchor (D4) is GPU/owner-gated and unavailable")
	ErrInsufficientItems = errors.New("heartexam: fewer clean items than the required sealed subset")
	ErrExamVersionReused = errors.New("heartexam: exam version already used by a prior promotion attempt")
	ErrContaminated      = errors.New("heartexam: exam item overlaps a training record (R-5)")
	ErrNotSealed         = errors.New("heartexam: exam is not sealed")
)

// ItemGenerator supplies candidate exam items. Production uses Qwen
// (heart.exam.author, §3.6.5), which is GPU/owner-gated; this interface is the
// clean seam for that work.
type ItemGenerator interface {
	Generate(stage Stage, count int) ([]Item, error)
}

// QwenItemGenerator is the GPU/owner-gated production generator. It is a stub:
// it fails closed so no GPU work is implied by this module.
type QwenItemGenerator struct{}

func (QwenItemGenerator) Generate(stage Stage, count int) ([]Item, error) {
	return nil, ErrGPUGated
}

// StaticItemSource is a GPU-free, deterministic ItemGenerator for synthetic
// items and unit tests. It returns a copy of its fixed pool for the stage.
type StaticItemSource struct {
	Pool []Item
}

func (s StaticItemSource) Generate(stage Stage, count int) ([]Item, error) {
	out := make([]Item, 0, len(s.Pool))
	for _, it := range s.Pool {
		if it.Stage == stage {
			out = append(out, it)
		}
	}
	if count > 0 && len(out) > count {
		out = out[:count]
	}
	return out, nil
}

// GoldAnchor is the owner-labelled human gold anchor (D4, >= 150 items per
// stage family, §3.6.5 anti-circularity). Production is owner-gated via the
// CLI; this interface is the clean seam. The state machine requires it before
// any promotion (a Qwen-only pass never promotes).
type GoldAnchor interface {
	Verified(stage Stage, family string) ([]Item, error)
	Count(stage Stage, family string) (int, error)
}

// OwnerGoldAnchor is the owner-gated gold anchor. It is a stub: it fails
// closed, so a Qwen-only pass can never fabricate the required evidence.
type OwnerGoldAnchor struct{}

func (OwnerGoldAnchor) Verified(stage Stage, family string) ([]Item, error) {
	return nil, ErrOwnerGated
}

func (OwnerGoldAnchor) Count(stage Stage, family string) (int, error) {
	return 0, ErrOwnerGated
}
