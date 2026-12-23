#!/usr/bin/env python3
"""T-776 recipe re-spike, static recipe layer (t35). Scratch only; no model, no GPU.

Turns a teacher corpus (teacher_corpus.py output: records with skill/prompt/completion)
into a training dataset under three recipe changes from the path_c_spike.md failure list:

  1. Span-verified targets: a record is kept only if every literal span its completion
     writes exists in the cluster's documents (span_verifier, token-boundary rule).
     Targets that invent spans are dropped, not trained on.
  2. Capped abstention: negatives (I-do-not-know rows) are at most ABSTAIN_SHARE of the
     final dataset (hn10 = 10 %, the best trade-off in the 0.5B/1.5B/3B runs).
  3. Deterministic output: sorted by (skill, prompt), shuffled with a fixed seed, so the
     dataset hash is reproducible.

Not done here (needs GPU, see report): training, scoring on held-out questions, 3 seeds,
the 3B arm, the I4/I5 gates. This file only produces the dataset and its audit.

Usage: recipe_respike.py --corpus corpus.json --docs docs.txt --out dataset.json [--seed 42]
"""
import argparse
import hashlib
import json
import random
import sys

sys.path.insert(0, "/home/gperry/Documents/GitHub/KNIRV/KNIRV_NETWORK/packages/KNIRVULORA/internal/compiler/engines/tests")
import span_verifier as sv  # noqa: E402

ABSTAIN_SHARE = 0.10
ABSTAIN_MARK = "no verified resolution"


def is_abstain(completion):
    return ABSTAIN_MARK in completion.lower()


def span_clean(completion, docs_text):
    """True if every span the completion writes is present in the cluster documents."""
    return not sv.unsupported_spans(completion, docs_text)


def build(records, docs_text, seed=42, abstain_share=ABSTAIN_SHARE):
    audit = {"input": len(records), "dropped_invented_span": 0, "abstain_in": 0, "abstain_kept": 0}
    answerable, abstain = [], []
    # canonical order first: the abstention cap must not depend on the input order
    records = sorted(records, key=lambda r: (r["prompt"], r["completion"]))
    for r in records:
        c = r["completion"]
        if not c or not c.strip():
            audit["dropped_invented_span"] += 1
            continue
        if is_abstain(c):
            audit["abstain_in"] += 1
            abstain.append(r)
            continue
        if not span_clean(c, docs_text):
            audit["dropped_invented_span"] += 1
            continue
        answerable.append(r)
    # cap abstention: abstain <= share * total, so abstain <= share/(1-share) * answerable
    cap = int(abstain_share / (1.0 - abstain_share) * len(answerable))
    rng = random.Random(seed)
    rng.shuffle(abstain)
    kept_abstain = abstain[:cap]
    audit["abstain_kept"] = len(kept_abstain)
    rows = [{"prompt": r["prompt"], "completion": r["completion"]} for r in answerable + kept_abstain]
    rows.sort(key=lambda x: (x["prompt"], x["completion"]))
    rng = random.Random(seed)
    rng.shuffle(rows)
    audit["output"] = len(rows)
    audit["abstain_share_out"] = round(len(kept_abstain) / len(rows), 4) if rows else 0.0
    audit["dataset_sha256"] = hashlib.sha256(json.dumps(rows, sort_keys=True).encode()).hexdigest()
    return rows, audit


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--corpus", required=True)
    ap.add_argument("--docs", required=True, help="text file with the cluster documents")
    ap.add_argument("--out", required=True)
    ap.add_argument("--seed", type=int, default=42)
    a = ap.parse_args()
    body = json.load(open(a.corpus))
    docs_text = open(a.docs, encoding="utf-8").read()
    rows, audit = build(body["records"], docs_text, a.seed)
    with open(a.out, "w") as f:
        json.dump(rows, f, indent=1)
    print(json.dumps(audit, indent=1))


if __name__ == "__main__":
    main()
