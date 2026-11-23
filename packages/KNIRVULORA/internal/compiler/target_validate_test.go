package compiler

import (
	"strings"
	"testing"

	"ulora/internal/api"
)

// A target with an unset param_count must be refused by every compiler entry
// point before any work directory, bundle read or engine call happens. The
// compiler is built with no engine and no config, so a missing check shows up as
// a failure or panic rather than a quiet pass.
func unsetParamCountTarget() api.BaseModelSpec {
	return api.BaseModelSpec{
		Family:             "hands-gpt",
		ParamCount:         "",
		HiddenSize:         768,
		IntermediateSize:   3072,
		NumAttentionHeads:  12,
		NumKeyValueHeads:   12,
		HeadDim:            64,
		NumLayers:          12,
		AttentionMechanism: "mha",
		ActivationFunc:     "tanh",
	}
}

func TestCompileClusterRefusesUnsetParamCountTarget(t *testing.T) {
	c := &Compiler{}
	_, err := c.CompileCluster("cluster-1",
		[]api.DatasetRecord{{Context: "c", CorrectedCompletion: "x", TargetModel: "hands-gpt"}},
		[]api.BaseModelSpec{unsetParamCountTarget()},
		api.CompileProvenance{SourceID: "src", SourceDatasetIDs: []string{"ds"}},
		CompileParams{})
	if err == nil || !strings.Contains(err.Error(), "param_count") {
		t.Fatalf("CompileCluster must refuse an unset param_count on the target, got: %v", err)
	}
}

func TestTransferRefusesUnsetParamCountTarget(t *testing.T) {
	c := &Compiler{}
	_, err := c.Transfer("/nonexistent/source.ulora", []api.BaseModelSpec{unsetParamCountTarget()})
	if err == nil || !strings.Contains(err.Error(), "param_count") {
		t.Fatalf("Transfer must refuse an unset param_count before reading the bundle, got: %v", err)
	}
}

func TestDeriveConnectorRefusesUnsetParamCountTarget(t *testing.T) {
	c := &Compiler{}
	_, err := c.DeriveConnector(unsetParamCountTarget(), [][]float64{{1}}, 0, 0)
	if err == nil || !strings.Contains(err.Error(), "param_count") {
		t.Fatalf("DeriveConnector must refuse an unset param_count before deriving a cache key, got: %v", err)
	}
}
