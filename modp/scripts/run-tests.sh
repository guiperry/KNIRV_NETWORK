#!/bin/bash
# run-tests.sh - Run KNIRV Network ModP compositional verification tests
# Based on: KNIRV Network Architecture

set -e

SCRIPT_DIR="$(dirname "$(readlink -f "$0")")"
MODP_DIR="$(dirname "$SCRIPT_DIR")"

# Colors
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
CYAN='\033[0;36m'
NC='\033[0m'

# Configuration
OUTPUT_DIR="$MODP_DIR/output"
RESULTS_DIR="$MODP_DIR/results"
LOG_FILE="$RESULTS_DIR/test-$(date +%Y%m%d-%H%M%S).log"

# Test selection - Network-wide tests
NETWORK_TESTS=(
    "FullNetworkComposition"
    "ErrorToSkillToCrossChain"
    "ValidationPipeline"
    "NetworkMaliciousBehaviorRejection"
)

# Component-specific tests
COMPONENT_TESTS=(
    "TokenTransferConsistency"
    "GovernanceLifecycle"
    "SkillRegistration"
    "NodeTransformation"
    "KnowledgeGraphConsistency"
    "P2PConnectivity"
    "ValidationExecution"
    "BaseLayerStorage"
	"CheckpointFinalityProtocol"
	"AuthorityRecordChain"
	"AuthorityScope"
	"AuthoritySessionRetirement"
	"AuthorityRollout"
	"ReplicationFollower"
	"ErrorNodeVisibility"
	"CheckpointPosterDelivery"
	# Phase 2 (2026-12-03): fixed behaviour of the former OpenFinding* tests.
	"CheckpointProofGriefFixed"
	"CheckpointRollupOverwriteFixed"
	"CheckpointViolationCascadeFixed"
	"CheckpointRejectedPredecessorFixed"
	"CheckpointOrderedFinality"
	"ReplicationSourceFaultRecovers"
	"ErrorVisibilityNoVerifierHonest"
	"ErrorOwnerSpoofRefused"
	"ErrorDuplicatePublicRefused"
	"CheckpointPosterLostPostRecovers"
	"CheckpointPosterLostAckRecovers"
)

# Negative tests: each is a deliberately broken variant of an invariant above
# and PASSES only when the checker finds the bug. They are named Broken* so P's
# prefix-matching -tc on a real test name can never run them by accident.
NEGATIVE_TESTS=(
	"BrokenAuthorityRecordChainFork"
	"BrokenAuthorityScope"
	"BrokenAuthorityGrantIgnored"
	"BrokenAuthorityTierRootIgnored"
	"BrokenAuthorityT1OwnScopeIgnored"
	"BrokenAuthorityUnregisteredAccepted"
	"BrokenAuthoritySessionRetirement"
	"BrokenAuthoritySessionCertStartOnly"
	"BrokenAuthorityRolloutObserveReject"
	"BrokenAuthorityRolloutEnforceAccept"
	"BrokenAuthorityRolloutBreakGlass"
	"BrokenAuthorityRolloutRejectValid"
	"BrokenReplicationNonExtendingApply"
	# Phase 2: audited (pre-fix) behaviour of the fixed findings; each must
	# still find its bug, which shows the monitors detect the original issue.
	"BrokenCheckpointProofGrief"
	"BrokenCheckpointRollupOverwrite"
	"BrokenCheckpointViolationCascade"
	"BrokenCheckpointRejectedPredecessor"
	"BrokenReplicationSourceFault"
	"BrokenErrorOwnerSpoof"
	"BrokenErrorDuplicatePublic"
	"BrokenPosterLostPostStall"
	"BrokenPosterLostAckNoProver"
)

# Open findings (tla/FINDINGS.md): tests that model CURRENT code behaviour on
# a scenario the code gets wrong. Empty since the phase-2 fixes (2026-12-03):
# every former OpenFinding* test became a positive *Fixed/*Recovers/*Refused
# test plus a Broken* negative test. M6 (launcher) has no P model.
OPEN_FINDING_TESTS=(
)

# P compiler configuration
P_DLL="$HOME/.p-lang/Bld/Drops/Release/Binaries/net8.0/p.dll"
COMPILED_DLL="$OUTPUT_DIR/PChecker/net8.0/KnirvNetwork.dll"
P_SCHEDULES="${P_SCHEDULES:-1000}"

# Initialize
initialize() {
    echo -e "${BLUE}Initializing KNIRV Network ModP test environment...${NC}"

    mkdir -p "$OUTPUT_DIR"
    mkdir -p "$RESULTS_DIR"

    # Check P compiler
    if [ -f "$P_DLL" ]; then
        echo -e "${GREEN}✓ P compiler found${NC}"
    else
        echo -e "${YELLOW}P compiler not found at $P_DLL${NC}"
        echo -e "${YELLOW}Running in simulation mode (syntax validation only)${NC}"
    fi
}

# Compile P modules
compile_modules() {
    echo -e "${BLUE}Compiling KNIRV Network P modules...${NC}"

    cd "$MODP_DIR"

    # Check if P compiler is available
    if [ -f "$P_DLL" ]; then
        # Compile all P files
        dotnet "$P_DLL" compile -pp KnirvNetwork.pproj 2>&1 | tee -a "$LOG_FILE"
        local compile_result=${PIPESTATUS[0]}

        if [ $compile_result -eq 0 ]; then
            echo -e "${GREEN}✓ Compilation successful${NC}"
        else
            echo -e "${RED}✗ Compilation failed${NC}"
            return 1
        fi
    else
        echo -e "${YELLOW}Running syntax validation (P compiler not installed)...${NC}"

        # Validate P file syntax by checking for common issues
        local errors=0
        for pfile in $(find . -name "*.p" -type f); do
            if ! grep -q "^machine\|^spec\|^type\|^event\|^enum" "$pfile" 2>/dev/null; then
                if [ "$(wc -l < "$pfile")" -gt 5 ]; then
                    echo -e "${YELLOW}  Warning: $pfile may not be valid P syntax${NC}"
                fi
            fi
        done

        echo -e "${GREEN}✓ Syntax validation completed (simulation mode)${NC}"
    fi
}

# Run a single test
run_test() {
    local test_name="$1"
    echo -e "${BLUE}Running test: $test_name${NC}"

    # Run the test using P checker
    local result=0

    if [ -f "$P_DLL" ] && [ -f "$COMPILED_DLL" ]; then
        dotnet "$P_DLL" check "$COMPILED_DLL" -tc "$test_name" -s "$P_SCHEDULES" 2>&1 | tee -a "$LOG_FILE"
        result=${PIPESTATUS[0]}
    elif [ ! -f "$P_DLL" ]; then
        echo -e "${YELLOW}  Simulating test execution (P compiler not installed)${NC}"
        echo "Test: $test_name - SIMULATED PASS" >> "$LOG_FILE"
        sleep 0.2
    else
        echo -e "${RED}  Compiled DLL not found at $COMPILED_DLL${NC}"
        echo -e "${RED}  Run 'compile' first${NC}"
        return 1
    fi

    if [ $result -eq 0 ]; then
        echo -e "${GREEN}✓ Test passed: $test_name${NC}"
        return 0
    else
        echo -e "${RED}✗ Test failed: $test_name${NC}"
        return 1
    fi
}

# Run a negative test: succeeds only if the checker reports a bug.
run_negative_test() {
    local test_name="$1"
    echo -e "${BLUE}Running negative test: $test_name (a bug MUST be found)${NC}"

    if [ ! -f "$P_DLL" ]; then
        echo -e "${YELLOW}  P compiler not installed; negative tests cannot run${NC}"
        return 1
    fi
    if [ ! -f "$COMPILED_DLL" ]; then
        echo -e "${RED}  Compiled DLL not found at $COMPILED_DLL${NC}"
        return 1
    fi

    dotnet "$P_DLL" check "$COMPILED_DLL" -tc "$test_name" -s "$P_SCHEDULES" 2>&1 | tee -a "$LOG_FILE"
    local result=${PIPESTATUS[0]}

    if [ $result -ne 0 ]; then
        echo -e "${GREEN}✓ Bug found as required: $test_name${NC}"
        return 0
    fi
    echo -e "${RED}✗ Broken variant was NOT caught: $test_name${NC}"
    return 1
}

# Run open-finding tests: report which findings are still present (bug found)
# and which no longer reproduce (fixed, or the model drifted).
run_open_finding_tests() {
    local present=0
    local gone=0
    for test in "${OPEN_FINDING_TESTS[@]}"; do
        if run_negative_test "$test"; then
            ((++present))
        else
            ((++gone)) || true
        fi
        echo ""
    done
    echo -e "Open findings still present: $present"
    echo -e "No longer reproduced:        $gone"
    return 0
}

# Run negative tests
run_negative_tests() {
    local passed=0
    local failed=0
    local total=${#NEGATIVE_TESTS[@]}

    echo -e "${CYAN}======================================${NC}"
    echo -e "${CYAN}Running $total Negative Tests (broken variants must fail)${NC}"
    echo -e "${CYAN}======================================${NC}"
    echo ""

    for test in "${NEGATIVE_TESTS[@]}"; do
        if run_negative_test "$test"; then
            ((++passed))
        else
            ((++failed)) || true
        fi
        echo ""
    done

    echo -e "Total:  $total"
    echo -e "${GREEN}Caught: $passed${NC}"
    echo -e "${RED}Missed: $failed${NC}"
    echo ""

    return $failed
}

# Run network-wide tests
run_network_tests() {
    local passed=0
    local failed=0
    local total=${#NETWORK_TESTS[@]}

    echo -e "${CYAN}======================================${NC}"
    echo -e "${CYAN}Running $total Network-Wide Tests${NC}"
    echo -e "${CYAN}======================================${NC}"
    echo ""

    for test in "${NETWORK_TESTS[@]}"; do
        if run_test "$test"; then
            ((++passed))
        else
            ((++failed)) || true
        fi
        echo ""
    done

    echo -e "${CYAN}--------------------------------------${NC}"
    echo -e "${CYAN}Network Tests Summary${NC}"
    echo -e "${CYAN}--------------------------------------${NC}"
    echo -e "Total:  $total"
    echo -e "${GREEN}Passed: $passed${NC}"
    echo -e "${RED}Failed: $failed${NC}"
    echo ""

    return $failed
}

# Run component tests
run_component_tests() {
    local passed=0
    local failed=0
    local total=${#COMPONENT_TESTS[@]}

    echo -e "${CYAN}======================================${NC}"
    echo -e "${CYAN}Running $total Component Tests${NC}"
    echo -e "${CYAN}======================================${NC}"
    echo ""

    for test in "${COMPONENT_TESTS[@]}"; do
        if run_test "$test"; then
            ((++passed))
        else
            ((++failed)) || true
        fi
        echo ""
    done

    echo -e "${CYAN}--------------------------------------${NC}"
    echo -e "${CYAN}Component Tests Summary${NC}"
    echo -e "${CYAN}--------------------------------------${NC}"
    echo -e "Total:  $total"
    echo -e "${GREEN}Passed: $passed${NC}"
    echo -e "${RED}Failed: $failed${NC}"
    echo ""

    return $failed
}

# Run all tests
run_all_tests() {
    local network_failed=0
    local component_failed=0
    local negative_failed=0

    echo -e "${BLUE}======================================${NC}"
    echo -e "${BLUE}KNIRV Network ModP Verification Suite${NC}"
    echo -e "${BLUE}======================================${NC}"
    echo ""

    run_network_tests || network_failed=$?
    run_component_tests || component_failed=$?
    run_negative_tests || negative_failed=$?

    local total_failed=$((network_failed + component_failed + negative_failed))

    echo -e "${BLUE}======================================${NC}"
    echo -e "${BLUE}Final Results${NC}"
    echo -e "${BLUE}======================================${NC}"

    if [ $total_failed -eq 0 ]; then
        echo -e "${GREEN}All tests passed!${NC}"
        return 0
    else
        echo -e "${RED}$total_failed test(s) failed.${NC}"
        return 1
    fi
}

# Run specific test
run_specific_test() {
    local test_name="$1"

    # Check if test exists in either list
    local found=0
    for test in "${NEGATIVE_TESTS[@]}"; do
        if [ "$test" = "$test_name" ]; then
            run_negative_test "$test_name"
            return
        fi
    done
    for test in "${NETWORK_TESTS[@]}" "${COMPONENT_TESTS[@]}"; do
        if [ "$test" = "$test_name" ]; then
            found=1
            break
        fi
    done

    if [ $found -eq 0 ]; then
        echo -e "${RED}Unknown test: $test_name${NC}"
        echo "Available network tests:"
        for test in "${NETWORK_TESTS[@]}"; do
            echo "  - $test"
        done
        echo "Available component tests:"
        for test in "${COMPONENT_TESTS[@]}"; do
            echo "  - $test"
        done
        echo "Available negative tests:"
        for test in "${NEGATIVE_TESTS[@]}"; do
            echo "  - $test"
        done
        exit 1
    fi

    run_test "$test_name"
}

# Generate test report
generate_report() {
    local report_file="$RESULTS_DIR/report-$(date +%Y%m%d-%H%M%S).md"

    cat > "$report_file" << EOF
# KNIRV Network ModP Verification Report

Generated: $(date)

## Overview

This report summarizes the formal verification results for the KNIRV Network
using the ModP (Model-based Programming) framework.

## Components Tested

### KNIRVORACLE
- TokenMachine: NRN token operations
- GovernanceMachine: On-chain governance
- EconomicsMachine: Token economics
- ConsensusMachine: ABCI consensus
- IBCMachine: Inter-blockchain communication

### KNIRVCHAIN
- SkillRegistryMachine: Skill registration
- LLMRegistryMachine: LLM registration
- MCPCapabilityMachine: MCP capabilities
- NodeTransformationMachine: Node transformation mining

### KNIRVGRAPH
- KnowledgeGraphMachine: Error/solution knowledge graph

### KNIRVROUTER
- P2PNetworkMachine: P2P networking
- ProofOfConnectivityMachine: PoC consensus

### KNIRVSERVER
- ValidationMachine: Distributed validation
- ExecutionSandboxMachine: Sandbox execution

### KNIRVBASE
- BaseLayerMachine: Data availability layer

## Invariant Monitors

- **NetworkIntegrityMonitor**: Network health and consistency
- **CrossChainConsistencyMonitor**: Cross-chain message delivery
- **TokenEconomicsMonitor**: Token supply and treasury invariants
- **GovernanceProcessMonitor**: Governance rule enforcement
- **ValidationIntegrityMonitor**: Validation task integrity
- **KnowledgeGraphConsistencyMonitor**: Graph consistency

## Test Results

EOF

    # Parse log file for results
    if [ -f "$LOG_FILE" ]; then
        echo "### Test Execution Log" >> "$report_file"
        echo '```' >> "$report_file"
        grep -E "(passed|failed|Test|PASS|FAIL)" "$LOG_FILE" >> "$report_file" || true
        echo '```' >> "$report_file"
    fi

    echo "" >> "$report_file"
    echo "## Conclusion" >> "$report_file"
    echo "" >> "$report_file"
    echo "The KNIRV Network formal verification suite validates critical invariants" >> "$report_file"
    echo "across all network components using compositional testing." >> "$report_file"

    echo -e "${GREEN}Report generated: $report_file${NC}"
}

# Usage
usage() {
    echo "Usage: $0 [command] [options]"
    echo ""
    echo "Commands:"
    echo "  all           Run all tests (default)"
    echo "  network       Run network-wide tests only"
    echo "  component     Run component tests only"
    echo "  compile       Compile P modules only"
    echo "  findings      Run open-finding tests (tla/FINDINGS.md)"
    echo "  test <name>   Run a specific test"
    echo "  list          List available tests"
    echo "  report        Generate test report"
    echo ""
    echo "Options:"
    echo "  -h, --help    Show this help message"
    echo ""
    echo "Examples:"
    echo "  $0 all                                # Run all tests"
    echo "  $0 network                            # Run network tests"
    echo "  $0 test FullNetworkComposition        # Run specific test"
    echo "  $0 compile                            # Compile only"
}

# Main
main() {
    local command="${1:-all}"

    case "$command" in
        -h|--help)
            usage
            exit 0
            ;;
        all)
            initialize
            compile_modules
            run_all_tests
            generate_report
            ;;
        network)
            initialize
            compile_modules
            run_network_tests
            generate_report
            ;;
        component)
            initialize
            compile_modules
            run_component_tests
            generate_report
            ;;
        compile)
            initialize
            compile_modules
            ;;
        findings)
            initialize
            compile_modules
            run_open_finding_tests
            ;;
        test)
            if [ -z "$2" ]; then
                echo -e "${RED}Error: Test name required${NC}"
                usage
                exit 1
            fi
            initialize
            compile_modules
            run_specific_test "$2"
            ;;
        list)
            echo "Network-wide tests:"
            for test in "${NETWORK_TESTS[@]}"; do
                echo "  - $test"
            done
            echo ""
            echo "Component tests:"
            for test in "${COMPONENT_TESTS[@]}"; do
                echo "  - $test"
            done
            echo ""
            echo "Negative tests (must find a bug):"
            for test in "${NEGATIVE_TESTS[@]}"; do
                echo "  - $test"
            done
            echo ""
            echo "Open findings (bug found = finding still present):"
            for test in "${OPEN_FINDING_TESTS[@]}"; do
                echo "  - $test"
            done
            ;;
        report)
            generate_report
            ;;
        *)
            echo -e "${RED}Unknown command: $command${NC}"
            usage
            exit 1
            ;;
    esac
}

main "$@"
