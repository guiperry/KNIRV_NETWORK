// error_visibility.p - KNIRVGRAPH error-node submission, dedup and visibility
// (artificial_identity_pivot.md 15.1), including the uncommitted working-tree
// edits audited 2026-12-03:
//   packages/KNIRVGRAPH/internal/locator/error_dedup.go (SubmitErrorNode,
//     submitErrorLocked: first writer wins, duplicates return the stored node)
//   packages/KNIRVGRAPH/internal/locator/error_visibility.go
//     (resolveSubmissionVisibility, errorNodeIDForOwner, ChangeErrorNodeVisibility)
//   packages/KNIRVGRAPH/internal/network/rpc.go createErrorCommit
//     (POST /graph/errors/commit: unauthenticated; Owner = signer_id as sent;
//      the signature is recorded, not verified)
//
// Cortex ids are small ints (0 = no owner). A node id is (scope, sig): scope 0
// is the global id of a public node, scope c > 0 the owner-scoped id of c's
// private node. Visibility: 1 private, 2 public.
//
// Phase 2 (FINDINGS M3/M7): cfg (fixed, verifier). fixed=true models the fix:
//   - M3 with a signature verifier installed (verifier=true): a commit whose
//     signer_id is not the actor is refused;
//   - M3 without a verifier: the private id is bound to the body (error_root),
//     modelled as scope = owner*100 + author, so a squatter cannot occupy the
//     victim's id (owner attribution stays unauthenticated: a documented
//     residual, so the positive spoof test runs with verifier=true);
//   - M7: publishing is refused while a public node with the same signature
//     exists, and a public submit dedups into any public node with that
//     signature.
// fixed=false keeps the audited behaviour (Broken* tests).

type ErrNodeId = (scope: int, sig: int);

event eErrSubmit: (actor: int, claimedOwner: int, sig: int, visibility: int, caller: machine);
event eErrSubmitted: (id: ErrNodeId, created: bool, authoredByCaller: bool);
event eErrPublish: (signer: int, id: ErrNodeId, caller: machine);
event eErrPublishResult: (ok: bool);
event eErrListPublic: (caller: machine);
event eErrPublicList: (ids: set[ErrNodeId]);

// Monitor-only observations.
event eErrCreated: (id: ErrNodeId, owner: int, author: int, visibility: int);
event eErrVisibilityChanged: (id: ErrNodeId, newVisibility: int);
event eErrOwnSubmissionResolved: (actor: int, id: ErrNodeId, author: int, visibility: int);
event eErrPublicListed: (ids: set[ErrNodeId]);

machine ErrorVisibilityMachine {
    var owner: map[ErrNodeId, int];
    var author: map[ErrNodeId, int];
    var vis: map[ErrNodeId, int];
    var id: ErrNodeId;
    var v: int;
    var out: set[ErrNodeId];
    var fixed: bool;
    var verifier: bool;
    var other: ErrNodeId;

    fun publicIdForSig(sig: int): ErrNodeId {
        var cand: ErrNodeId;
        foreach (cand in keys(vis)) {
            if (cand.sig == sig && vis[cand] == 2) {
                return cand;
            }
        }
        return (scope = -1, sig = sig);
    }

    start state Init {
        entry (cfg: (fixed: bool, verifier: bool)) {
            fixed = cfg.fixed;
            verifier = cfg.verifier;
            goto Active;
        }
    }

    state Active {
        on eErrSubmit do (p: (actor: int, claimedOwner: int, sig: int, visibility: int, caller: machine)) {
            if (fixed && verifier && p.claimedOwner != 0 && p.actor != p.claimedOwner) {
                // M3: the commit signature does not verify for signer_id.
                send p.caller, eErrSubmitted, (id = (scope = -1, sig = p.sig), created = false, authoredByCaller = false);
                return;
            }
            // resolveSubmissionVisibility: the commit route always names a signer,
            // so an empty request is private.
            v = p.visibility;
            if (v == 0) {
                v = 1;
            }
            if (v == 1) {
                id = (scope = p.claimedOwner, sig = p.sig);
                if (fixed && !verifier) {
                    // M3 without a verifier: content-bound private id.
                    id = (scope = p.claimedOwner * 100 + p.actor, sig = p.sig);
                }
            } else {
                id = (scope = 0, sig = p.sig);
                if (fixed) {
                    // M7: dedup into any existing public node for the signature.
                    other = publicIdForSig(p.sig);
                    if (other.scope != -1) {
                        id = other;
                    }
                }
            }
            if (id in vis) {
                if (p.actor == p.claimedOwner) {
                    announce eErrOwnSubmissionResolved, (actor = p.actor, id = id, author = author[id], visibility = v);
                }
                send p.caller, eErrSubmitted, (id = id, created = false, authoredByCaller = (author[id] == p.actor));
                return;
            }
            owner[id] = p.claimedOwner;
            author[id] = p.actor;
            vis[id] = v;
            announce eErrCreated, (id = id, owner = p.claimedOwner, author = p.actor, visibility = v);
            send p.caller, eErrSubmitted, (id = id, created = true, authoredByCaller = true);
        }

        on eErrPublish do (p: (signer: int, id: ErrNodeId, caller: machine)) {
            // Owner-signed private -> public; public -> private is refused.
            if (!(p.id in vis) || owner[p.id] != p.signer || vis[p.id] != 1) {
                send p.caller, eErrPublishResult, (ok = false,);
                return;
            }
            if (fixed && publicIdForSig(p.id.sig).scope != -1) {
                // M7: a public node for this signature already exists.
                send p.caller, eErrPublishResult, (ok = false,);
                return;
            }
            vis[p.id] = 2;
            announce eErrVisibilityChanged, (id = p.id, newVisibility = 2);
            send p.caller, eErrPublishResult, (ok = true,);
        }

        on eErrListPublic do (p: (caller: machine)) {
            // VisibleErrorNodes(ReadGrant{}) on the public /graph/errors listing.
            out = default(set[ErrNodeId]);
            foreach (id in keys(vis)) {
                if (vis[id] == 2) {
                    out += (id);
                }
            }
            announce eErrPublicListed, (ids = out,);
            send p.caller, eErrPublicList, (ids = out,);
        }
    }
}

spec ErrorVisibilityMonitor observes eErrCreated, eErrVisibilityChanged, eErrOwnSubmissionResolved, eErrPublicListed {
    var visOf: map[ErrNodeId, int];
    var publicPerSig: map[int, int];
    var id: ErrNodeId;

    start state Monitoring {
        on eErrCreated do (c: (id: ErrNodeId, owner: int, author: int, visibility: int)) {
            assert c.owner == 0 || c.owner == c.author, "the recorded owner of an error node is the party that wrote it";
            visOf[c.id] = c.visibility;
            if (c.visibility == 2) {
                if (!(c.id.sig in publicPerSig)) {
                    publicPerSig[c.id.sig] = 0;
                }
                publicPerSig[c.id.sig] = publicPerSig[c.id.sig] + 1;
                assert publicPerSig[c.id.sig] <= 1, "dedup: at most one public node per error signature";
            }
        }

        on eErrVisibilityChanged do (c: (id: ErrNodeId, newVisibility: int)) {
            assert visOf[c.id] == 1 && c.newVisibility == 2, "visibility only moves private -> public";
            visOf[c.id] = 2;
            if (!(c.id.sig in publicPerSig)) {
                publicPerSig[c.id.sig] = 0;
            }
            publicPerSig[c.id.sig] = publicPerSig[c.id.sig] + 1;
            assert publicPerSig[c.id.sig] <= 1, "dedup: at most one public node per error signature";
        }

        on eErrOwnSubmissionResolved do (r: (actor: int, id: ErrNodeId, author: int, visibility: int)) {
            assert r.visibility != 1 || r.author == r.actor, "a cortex filing its own private error never receives someone else's node body";
        }

        on eErrPublicListed do (l: (ids: set[ErrNodeId])) {
            foreach (id in l.ids) {
                assert id in visOf && visOf[id] == 2, "the public listing never contains a private node";
            }
        }
    }
}

// Honest workload: cortexes 1 and 2 file private and public errors under
// their own names, one publishes, the public listing is read. Expected to PASS.
machine ErrorVisibilityHonestDriver {
    var g: machine;

    start state Init {
        entry (cfg: (fixed: bool, verifier: bool)) {
            g = new ErrorVisibilityMachine((fixed = cfg.fixed, verifier = cfg.verifier));
            send g, eErrSubmit, (actor = 1, claimedOwner = 1, sig = 7, visibility = 0, caller = this);
            send g, eErrSubmit, (actor = 2, claimedOwner = 2, sig = 7, visibility = 0, caller = this);
            send g, eErrSubmit, (actor = 2, claimedOwner = 2, sig = 8, visibility = 2, caller = this);
            send g, eErrSubmit, (actor = 1, claimedOwner = 1, sig = 8, visibility = 2, caller = this);
            send g, eErrListPublic, (caller = this,);
        }
        ignore eErrSubmitted, eErrPublicList, eErrPublishResult;
    }
}

// M3: cortex 9 commits as signer 1 first; then cortex 1 files the same error.
machine ErrorVisibilitySpoofDriver {
    var g: machine;

    start state Init {
        entry (cfg: (fixed: bool, verifier: bool)) {
            g = new ErrorVisibilityMachine((fixed = cfg.fixed, verifier = cfg.verifier));
            send g, eErrSubmit, (actor = 9, claimedOwner = 1, sig = 7, visibility = 1, caller = this);
            send g, eErrSubmit, (actor = 1, claimedOwner = 1, sig = 7, visibility = 0, caller = this);
        }
        ignore eErrSubmitted, eErrPublicList, eErrPublishResult;
    }
}

// M7: an owner publishes a private node whose signature already has a public
// node; a third cortex then submits the same signature publicly.
machine ErrorVisibilityDupPublicDriver {
    var g: machine;

    start state Init {
        entry (cfg: (fixed: bool, verifier: bool)) {
            g = new ErrorVisibilityMachine((fixed = cfg.fixed, verifier = cfg.verifier));
            send g, eErrSubmit, (actor = 1, claimedOwner = 1, sig = 7, visibility = 0, caller = this);
            send g, eErrSubmit, (actor = 2, claimedOwner = 2, sig = 7, visibility = 2, caller = this);
            send g, eErrPublish, (signer = 1, id = (scope = 1, sig = 7), caller = this);
            send g, eErrSubmit, (actor = 3, claimedOwner = 3, sig = 7, visibility = 2, caller = this);
        }
        ignore eErrSubmitted, eErrPublicList, eErrPublishResult;
    }
}

machine ErrorVisibilityHonestMain { start state Init { entry { new ErrorVisibilityHonestDriver((fixed = true, verifier = true)); } } }
machine ErrorVisibilityHonestNoVerifierMain { start state Init { entry { new ErrorVisibilityHonestDriver((fixed = true, verifier = false)); } } }
machine ErrorVisibilitySpoofFixedMain { start state Init { entry { new ErrorVisibilitySpoofDriver((fixed = true, verifier = true)); } } }
machine ErrorVisibilitySpoofBrokenMain { start state Init { entry { new ErrorVisibilitySpoofDriver((fixed = false, verifier = false)); } } }
machine ErrorVisibilityDupPublicFixedMain { start state Init { entry { new ErrorVisibilityDupPublicDriver((fixed = true, verifier = true)); } } }
machine ErrorVisibilityDupPublicBrokenMain { start state Init { entry { new ErrorVisibilityDupPublicDriver((fixed = false, verifier = false)); } } }

module ErrorVisibilityHonestModule = { ErrorVisibilityHonestMain, ErrorVisibilityHonestDriver, ErrorVisibilityMachine };
module ErrorVisibilityHonestNoVerifierModule = { ErrorVisibilityHonestNoVerifierMain, ErrorVisibilityHonestDriver, ErrorVisibilityMachine };
module ErrorVisibilitySpoofFixedModule = { ErrorVisibilitySpoofFixedMain, ErrorVisibilitySpoofDriver, ErrorVisibilityMachine };
module ErrorVisibilitySpoofBrokenModule = { ErrorVisibilitySpoofBrokenMain, ErrorVisibilitySpoofDriver, ErrorVisibilityMachine };
module ErrorVisibilityDupPublicFixedModule = { ErrorVisibilityDupPublicFixedMain, ErrorVisibilityDupPublicDriver, ErrorVisibilityMachine };
module ErrorVisibilityDupPublicBrokenModule = { ErrorVisibilityDupPublicBrokenMain, ErrorVisibilityDupPublicDriver, ErrorVisibilityMachine };

test ErrorNodeVisibility [main = ErrorVisibilityHonestMain]:
    assert ErrorVisibilityMonitor in ErrorVisibilityHonestModule;

test ErrorVisibilityNoVerifierHonest [main = ErrorVisibilityHonestNoVerifierMain]:
    assert ErrorVisibilityMonitor in ErrorVisibilityHonestNoVerifierModule;

// Fixed behaviour (phase 2): positive.
test ErrorOwnerSpoofRefused [main = ErrorVisibilitySpoofFixedMain]:
    assert ErrorVisibilityMonitor in ErrorVisibilitySpoofFixedModule;

test ErrorDuplicatePublicRefused [main = ErrorVisibilityDupPublicFixedMain]:
    assert ErrorVisibilityMonitor in ErrorVisibilityDupPublicFixedModule;

// Audited behaviour (were OpenFinding*): must find the bug.
test BrokenErrorOwnerSpoof [main = ErrorVisibilitySpoofBrokenMain]:
    assert ErrorVisibilityMonitor in ErrorVisibilitySpoofBrokenModule;

test BrokenErrorDuplicatePublic [main = ErrorVisibilityDupPublicBrokenMain]:
    assert ErrorVisibilityMonitor in ErrorVisibilityDupPublicBrokenModule;
