"""T-776 recipe gap tests (t38, scratch). Covers boundary and determinism cases the
t35 recipe tests (test_recipe_respike.py) do not: abstention cap edges, seed
sensitivity, permutation invariance on a mixed set, and the audit counters."""
import os
import random
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import t776_recipe_respike as rr  # noqa: E402  (added by the recipe patch, sha aa81e2f5...)

DOCS = (
    "Run `pytest --cov` to measure coverage. Set CACHE_DIR to change the cache. "
    "Use --rep 2 for two reps. Check status code K1234 after fixing."
)
ANS = "Set CACHE_DIR now."
ABS = "I have no verified resolution for ERR_X; escalate."


def rec(prompt, completion, skill="s0"):
    return {"skill": skill, "prompt": prompt, "completion": completion}


def test_zero_answerable_drops_all_abstain():
    recs = [rec(f"n{i}", ABS) for i in range(5)]
    rows, audit = rr.build(recs, DOCS, seed=1)
    assert rows == []
    assert audit["abstain_in"] == 5 and audit["abstain_kept"] == 0
    assert audit["abstain_share_out"] == 0.0


def test_cap_boundary_exact():
    # cap = int(0.10/0.90 * 9) = 1 -> 1 abstain kept beside 9 answerable (10%)
    answerable = [rec(f"a{i}", ANS) for i in range(9)]
    abst = [rec(f"n{i}", ABS) for i in range(10)]
    rows, audit = rr.build(answerable + abst, DOCS, seed=5)
    assert audit["abstain_kept"] == 1
    assert len(rows) == 10
    assert audit["abstain_share_out"] == 0.1


def test_under_cap_keeps_all_abstain():
    answerable = [rec(f"a{i}", ANS) for i in range(90)]
    abst = [rec(f"n{i}", ABS) for i in range(3)]
    rows, audit = rr.build(answerable + abst, DOCS, seed=5)
    assert audit["abstain_kept"] == 3
    assert audit["output"] == 93


def test_seed_changes_abstain_subset_not_size():
    answerable = [rec(f"a{i}", ANS) for i in range(90)]
    abst = [rec(f"n{i}", ABS) for i in range(60)]
    r1, a1 = rr.build(answerable + abst, DOCS, seed=1)
    r2, a2 = rr.build(answerable + abst, DOCS, seed=2)
    assert a1["abstain_kept"] == a2["abstain_kept"]
    s1 = {r["prompt"] for r in r1 if rr.is_abstain(r["completion"])}
    s2 = {r["prompt"] for r in r2 if rr.is_abstain(r["completion"])}
    assert s1 != s2  # different seed, different abstention subset


def test_same_seed_same_output_under_permutation():
    recs = [rec(f"a{i}", ANS) for i in range(40)]
    recs += [rec(f"n{i}", ABS) for i in range(30)]
    recs += [rec("bad", "Run `ghost --zap` now.")]
    _, base = rr.build(recs, DOCS, seed=9)
    for k in range(5):
        shuffled = recs[:]
        random.Random(k).shuffle(shuffled)
        _, a = rr.build(shuffled, DOCS, seed=9)
        assert a["dataset_sha256"] == base["dataset_sha256"]
        assert a["abstain_kept"] == base["abstain_kept"]


def test_audit_counts_add_up():
    recs = [
        rec("a1", ANS),
        rec("a2", "Run `ghost --zap` now."),  # invented span
        rec("n1", ABS),
        rec("e1", "   "),  # empty
    ]
    rows, audit = rr.build(recs, DOCS, seed=1)
    assert audit["input"] == 4
    assert audit["dropped_invented_span"] == 2  # invented + empty (see note)
    assert audit["abstain_in"] == 1
    assert audit["abstain_kept"] == 0  # cap = int(0.1/0.9*1) = 0
    assert audit["output"] == len(rows) == 1
