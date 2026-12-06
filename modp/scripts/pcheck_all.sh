#!/usr/bin/env bash
# Runs every P test case and prints pass / BUG / ERR per case.
P_CMD="${P_CMD:-p}"
DLL="${DLL:-output/PChecker/net8.0/KnirvNetwork.dll}"
S="${P_SCHEDULES:-1000}"
TESTS="FullNetworkComposition ErrorToSkillToCrossChain ValidationPipeline NetworkMaliciousBehaviorRejection TokenTransferConsistency GovernanceLifecycle SkillRegistration NodeTransformation KnowledgeGraphConsistency P2PConnectivity ValidationExecution BaseLayerStorage CheckpointFinalityProtocol AuthorityRecordChain AuthorityScope AuthoritySessionRetirement AuthorityRollout ReplicationFollower ErrorNodeVisibility CheckpointPosterDelivery CheckpointProofGriefFixed CheckpointRollupOverwriteFixed CheckpointViolationCascadeFixed CheckpointRejectedPredecessorFixed CheckpointOrderedFinality ReplicationSourceFaultRecovers ErrorVisibilityNoVerifierHonest ErrorOwnerSpoofRefused ErrorDuplicatePublicRefused CheckpointPosterLostPostRecovers CheckpointPosterLostAckRecovers BrokenAuthorityRecordChainFork BrokenAuthorityScope BrokenAuthorityGrantIgnored BrokenAuthorityTierRootIgnored BrokenAuthorityT1OwnScopeIgnored BrokenAuthorityUnregisteredAccepted BrokenAuthoritySessionRetirement BrokenAuthoritySessionCertStartOnly BrokenAuthorityRolloutObserveReject BrokenAuthorityRolloutEnforceAccept BrokenAuthorityRolloutBreakGlass BrokenAuthorityRolloutRejectValid BrokenReplicationNonExtendingApply BrokenCheckpointProofGrief BrokenCheckpointRollupOverwrite BrokenCheckpointViolationCascade BrokenCheckpointRejectedPredecessor BrokenReplicationSourceFault BrokenErrorOwnerSpoof BrokenErrorDuplicatePublic BrokenPosterLostPostStall BrokenPosterLostAckNoProver"
[ -n "${1:-}" ] && TESTS="$*"
for t in $TESTS; do
  rm -rf PCheckerOutput/BugFinding
  out=$($P_CMD check "$DLL" -tc "$t" -s "$S" 2>&1)
  if echo "$out" | grep -q "Found 0 bugs"; then r=pass
  elif echo "$out" | grep -qE "Found [1-9][0-9]* bug"; then r="BUG: $(grep -h -m1 '<ErrorLog>' PCheckerOutput/BugFinding/*_0_0.txt 2>/dev/null | sed 's/<ErrorLog> //' | cut -c1-170)"
  else r="ERR: $(echo "$out" | tail -3 | tr '\n' ' ' | cut -c1-200)"; fi
  printf '%-42s %s\n' "$t" "$r"
done
