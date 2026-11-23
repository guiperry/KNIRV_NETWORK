package graph

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"google.golang.org/protobuf/encoding/protojson"
	gproto "google.golang.org/protobuf/proto"

	"KNIRVCHAIN/internal/database"
	"KNIRVCHAIN/internal/errors"
	pb "KNIRVCHAIN/internal/protocol/proto"
)

// errorNodeKeyPrefix is the LevelDB key prefix for error nodes. It is a
// contract: ListNodesByType("error_node") scans it. Do not change it.
const errorNodeKeyPrefix = "error_node:"

// errorNodesCollection is the ChromaDB collection error nodes are mirrored into.
const errorNodesCollection = "knirvchain_nodes"

// Canonical ErrorNode lifecycle statuses. These are the exact strings the chain
// has always persisted (see the status comment on ErrorNode in graph.proto).
const (
	ErrorNodeStatusOpen       = "Open"
	ErrorNodeStatusInProgress = "InProgress"
	ErrorNodeStatusResolved   = "Resolved"
	ErrorNodeStatusValidated  = "Validated"
	ErrorNodeStatusRejected   = "Rejected"
)

// EffectiveErrorNodeStatus returns the canonical status for a stored or wire
// status string.
//
// Policy (D3-4): the empty string means Open, matching the proto-to-record
// conversion the chain used before this change. Every other value must be one
// of the five canonical strings, exactly. There is no case folding: "open" and
// "Bogus" are errors, never silently rewritten.
func EffectiveErrorNodeStatus(status string) (string, error) {
	switch status {
	case "":
		return ErrorNodeStatusOpen, nil
	case ErrorNodeStatusOpen, ErrorNodeStatusInProgress, ErrorNodeStatusResolved,
		ErrorNodeStatusValidated, ErrorNodeStatusRejected:
		return status, nil
	default:
		return "", errors.NewValidationError("unknown node status: " + status)
	}
}

// protoJSONWrite is the stored encoding: protojson with proto field names.
// protojson output is NOT byte-stable across runs (Q-h). Never hash it; use
// CanonicalErrorNodeBytes for anything that needs a stable digest.
var protoJSONWrite = protojson.MarshalOptions{UseProtoNames: true}

// protoJSONRead is strict: unknown fields fail the read (D2 rule). A row the
// current schema cannot represent is an error, not a silent drop.
var protoJSONRead = protojson.UnmarshalOptions{DiscardUnknown: false}

func errorNodeKey(id string) []byte {
	return []byte(errorNodeKeyPrefix + id)
}

// EncodeErrorNode validates and encodes a canonical ErrorNode for storage. It
// returns the protojson bytes and the normalised copy that was encoded. The
// caller's node is never modified.
func EncodeErrorNode(node *pb.ErrorNode) ([]byte, *pb.ErrorNode, error) {
	if node == nil {
		return nil, nil, errors.NewValidationError("node cannot be nil")
	}
	if node.GetId() == "" {
		return nil, nil, errors.NewValidationError("id cannot be empty")
	}
	status, err := EffectiveErrorNodeStatus(node.GetStatus())
	if err != nil {
		return nil, nil, err
	}
	stored := gproto.Clone(node).(*pb.ErrorNode)
	stored.Status = status

	data, err := protoJSONWrite.Marshal(stored)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to marshal error node: %w", err)
	}
	return data, stored, nil
}

// DecodeErrorNode strictly decodes a stored row and normalises its status. It
// does not check the key; GetErrorNode does that.
func DecodeErrorNode(data []byte) (*pb.ErrorNode, error) {
	var node pb.ErrorNode
	if err := protoJSONRead.Unmarshal(data, &node); err != nil {
		return nil, fmt.Errorf("failed to unmarshal error node: %w", err)
	}
	status, err := EffectiveErrorNodeStatus(node.GetStatus())
	if err != nil {
		return nil, err
	}
	node.Status = status
	return &node, nil
}

// ChromaErrorNodeMetadata maps the semantic fields of a canonical ErrorNode to
// the ChromaDB metadata keys the chain has always written. The keys and value
// types are unchanged from the pre-proto record.
func ChromaErrorNodeMetadata(node *pb.ErrorNode) map[string]interface{} {
	return map[string]interface{}{
		"type":          "error_node",
		"error_type":    node.GetErrorType(),
		"model_origin":  node.GetModelOrigin(),
		"failure_count": node.GetFailureCount(),
		"created_at":    node.GetCreatedAt(),
		"status":        node.GetStatus(),
	}
}

// CanonicalErrorNodeBytes returns a deterministic binary encoding of an
// ErrorNode. Two logically equal nodes produce identical bytes regardless of
// map insertion order. Use this, not protojson text, for hashing and sealing.
func CanonicalErrorNodeBytes(node *pb.ErrorNode) ([]byte, error) {
	if node == nil {
		return nil, errors.NewValidationError("node cannot be nil")
	}
	return gproto.MarshalOptions{Deterministic: true}.Marshal(node)
}

// ErrorNodeDigest is the hex SHA-256 of CanonicalErrorNodeBytes.
func ErrorNodeDigest(node *pb.ErrorNode) (string, error) {
	b, err := CanonicalErrorNodeBytes(node)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// StoreErrorNode persists a canonical ErrorNode under error_node:<id> and
// mirrors its semantic fields into ChromaDB for semantic search. An unknown
// status is rejected before anything is written. An empty status is stored as
// Open.
func (ns *NodeStore) StoreErrorNode(node *pb.ErrorNode) error {
	ns.mutex.Lock()
	defer ns.mutex.Unlock()

	data, stored, err := EncodeErrorNode(node)
	if err != nil {
		return err
	}

	if err := ns.db.Put(errorNodeKey(stored.GetId()), data); err != nil {
		return fmt.Errorf("failed to store error node: %w", err)
	}

	// Store in ChromaDB for semantic search
	if ns.chroma != nil {
		content := fmt.Sprintf("Error Type: %s, Signature: %s, Model: %s, Context: %v",
			stored.GetErrorType(), stored.GetErrorSignature(), stored.GetModelOrigin(), stored.GetContext().AsMap())

		doc := database.Document{
			ID:       stored.GetId(),
			Content:  content,
			Metadata: ChromaErrorNodeMetadata(stored),
		}

		if err := ns.chroma.AddDocuments(errorNodesCollection, []database.Document{doc}); err != nil {
			// Log warning but don't fail the operation
			fmt.Printf("Warning: failed to store error node in ChromaDB: %v\n", err)
		}
	}

	return nil
}

// GetErrorNode retrieves a canonical ErrorNode by ID. It fails loudly on a row
// that does not decode strictly, on an unknown status, or whose stored id does
// not match the key.
func (ns *NodeStore) GetErrorNode(id string) (*pb.ErrorNode, error) {
	ns.mutex.RLock()
	defer ns.mutex.RUnlock()

	data, err := ns.db.Get(errorNodeKey(id))
	if err != nil {
		return nil, fmt.Errorf("failed to get error node: %w", err)
	}

	node, err := DecodeErrorNode(data)
	if err != nil {
		return nil, fmt.Errorf("error node %s: %w", id, err)
	}
	if node.GetId() != id {
		return nil, fmt.Errorf("error node %s: stored id %q does not match key", id, node.GetId())
	}
	return node, nil
}

// RawErrorNodeStatusEligible reports whether a status string exactly as stored
// allows skill mining. Only the literal "Open" and "InProgress" qualify. An
// unmigrated empty status is not eligible, which keeps the pre-D3b mining
// behaviour. GetErrorNode normalises "" to Open for every reader, so the
// mining gate must check the raw value from ErrorNodeRawStatus instead.
func RawErrorNodeStatusEligible(raw string) bool {
	return raw == ErrorNodeStatusOpen || raw == ErrorNodeStatusInProgress
}

// ErrorNodeRawStatus returns the status string exactly as stored under
// error_node:<id>, without the Open normalisation. An unmigrated row returns "".
// The row must still decode (unknown fields fail), so this never reports the
// status of a row GetErrorNode would reject.
func (ns *NodeStore) ErrorNodeRawStatus(id string) (string, error) {
	ns.mutex.RLock()
	defer ns.mutex.RUnlock()

	data, err := ns.db.Get(errorNodeKey(id))
	if err != nil {
		return "", fmt.Errorf("failed to get error node: %w", err)
	}
	if _, err := DecodeErrorNode(data); err != nil {
		return "", fmt.Errorf("error node %s: %w", id, err)
	}
	var row struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return "", fmt.Errorf("error node %s: raw status: %w", id, err)
	}
	return row.Status, nil
}

// ErrorNodeDecodeSkip records one stored error node row that could not be
// decoded during a scan.
type ErrorNodeDecodeSkip struct {
	ID  string
	Err error
}

// ScanErrorNodes returns every error node that decodes, plus one entry per row
// that does not. Nothing is dropped silently: callers see the count of skipped
// rows and why each failed. The returned error is non-nil only when listing
// the ids fails.
func (ns *NodeStore) ScanErrorNodes() ([]*pb.ErrorNode, []ErrorNodeDecodeSkip, error) {
	ids, err := ns.ListNodesByType("error_node")
	if err != nil {
		return nil, nil, fmt.Errorf("list error nodes: %w", err)
	}
	var nodes []*pb.ErrorNode
	var skipped []ErrorNodeDecodeSkip
	for _, id := range ids {
		node, err := ns.GetErrorNode(id)
		if err != nil {
			skipped = append(skipped, ErrorNodeDecodeSkip{ID: id, Err: err})
			continue
		}
		nodes = append(nodes, node)
	}
	return nodes, skipped, nil
}
