package locator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
)

// EmbeddingProvider generates vector embeddings for text.
type EmbeddingProvider interface {
	Embed(text string) ([]float64, error)
	EmbedBatch(texts []string) ([][]float64, error)
}

// LocatorSystem manages Resolution Locators
type LocatorSystem struct {
	localPeerID        string
	vectors            map[string]*ResolutionLocator
	errorNodes         map[string]*ErrorNode
	errorStore         ErrorNodeKV                       // nil: error nodes are memory-only
	errorDedup         map[string]*errorDedupRecord      // per-node originator and sightings (D5a)
	nearMatch          NearMatchFunc                     // nil until the DRQ similarity config exists
	errorVisibility    map[string]*ErrorVisibilityRecord // per-node visibility sidecars (15.1)
	visibilityVerifier VisibilityVerifier                // nil: visibility changes fail closed
	ownerSalts         map[string][]byte                 // per-owner dedup salts by owner digest (T-241 U2)
	ownerSaltMutex     sync.Mutex                        // serializes salt get-or-create; never held with errorsMutex
	skillNodes         map[string]*SkillNode
	contextNodes       map[string]*ContextNode
	ideaNodes          map[string]*IdeaNode
	ideaStore          IdeaStore            // T-348: durable per-partition store; nil keeps ideas in memory only
	ideaVectors        map[string][]float64 // Story 4B: description embedding per private idea ID
	ideaRefusals       int                  // Story 4B: candidates refused at the owner gate
	capabilityNodes    map[string]*CapabilityNode
	propertyNodes      map[string]*PropertyNode
	vectorsMutex       sync.RWMutex
	errorsMutex        sync.RWMutex
	skillsMutex        sync.RWMutex
	contextMutex       sync.RWMutex
	ideaMutex          sync.RWMutex
	capabilityMutex    sync.RWMutex
	propertyMutex      sync.RWMutex
	updateChannel      chan LocatorUpdate
	config             *LocatorConfig
	embedding          EmbeddingProvider
	ideaEmb            ideaEmbedding // T-244 I4: idea text provider + OQ-43 B consent gate
	ctx                context.Context
	cancel             context.CancelFunc
	stopOnce           sync.Once

	// visibilityHistoryVerifier checks stored v2 visibility chain entries on
	// reload (T-241 U1) and reports their signed issue time (T-353). nil:
	// stored v2 entries read private.
	visibilityHistoryVerifier VisibilityHistoryVerifier
}

// NewLocatorSystem creates a new NRV system instance
func NewLocatorSystem(peerID string, config *LocatorConfig) *LocatorSystem {
	if config == nil {
		config = DefaultLocatorConfig()
	}

	ctx, cancel := context.WithCancel(context.Background())

	return &LocatorSystem{
		localPeerID:     peerID,
		vectors:         make(map[string]*ResolutionLocator),
		errorNodes:      make(map[string]*ErrorNode),
		skillNodes:      make(map[string]*SkillNode),
		contextNodes:    make(map[string]*ContextNode),
		ideaVectors:     make(map[string][]float64),
		ideaNodes:       make(map[string]*IdeaNode),
		capabilityNodes: make(map[string]*CapabilityNode),
		propertyNodes:   make(map[string]*PropertyNode),
		updateChannel:   make(chan LocatorUpdate, 100),
		config:          config,
		ctx:             ctx,
		cancel:          cancel,
	}
}

// Start initializes and starts the NRV system
func (nrv *LocatorSystem) Start() error {
	log.Println("Starting NRV System...")

	go nrv.processVectorUpdates()
	go nrv.periodicVectorMaintenance()

	return nil
}

// SetEmbeddingProvider injects an embedding provider for vectorizing error contexts.
func (nrv *LocatorSystem) SetEmbeddingProvider(ep EmbeddingProvider) {
	nrv.embedding = ep
}

// GetEmbeddingProvider returns the current embedding provider (may be nil).
func (nrv *LocatorSystem) GetEmbeddingProvider() EmbeddingProvider {
	return nrv.embedding
}

// Stop shuts down the NRV system
func (nrv *LocatorSystem) Stop() error {
	nrv.stopOnce.Do(func() {
		log.Println("Stopping NRV System...")
		nrv.cancel()
		close(nrv.updateChannel)
	})
	return nil
}

// CreateVector creates a new resolution locator
func (nrv *LocatorSystem) CreateVector(targetHash string, coordinates []float64, metadata map[string]interface{}) (*ResolutionLocator, error) {
	vectorID := nrv.generateVectorID(targetHash, coordinates)

	vector := &ResolutionLocator{
		ID:          vectorID,
		SourcePeer:  nrv.localPeerID,
		TargetHash:  targetHash,
		Coordinates: coordinates,
		Confidence:  1.0, // Initial confidence
		Timestamp:   time.Now(),
		Metadata:    metadata,
		Signatures:  []LocatorSignature{},
	}

	// Sign the vector
	signature, err := nrv.signVector(vector)
	if err != nil {
		return nil, fmt.Errorf("failed to sign vector: %w", err)
	}

	vector.Signatures = append(vector.Signatures, LocatorSignature{
		PeerID:    nrv.localPeerID,
		Signature: signature,
		Timestamp: time.Now(),
	})

	// Store locally
	nrv.vectorsMutex.Lock()
	nrv.vectors[vectorID] = vector
	nrv.vectorsMutex.Unlock()

	// Notify update channel
	select {
	case nrv.updateChannel <- LocatorUpdate{
		Vector:    vector,
		Operation: "create",
	}:
	default:
		log.Printf("Warning: Update channel full, dropping vector update")
	}

	return vector, nil
}

// ResolveTarget finds vectors for a given target hash
func (nrv *LocatorSystem) ResolveTarget(targetHash string) ([]*ResolutionLocator, error) {
	// Check local vectors
	var localVectors []*ResolutionLocator
	nrv.vectorsMutex.RLock()
	for _, vector := range nrv.vectors {
		if vector.TargetHash == targetHash {
			localVectors = append(localVectors, vector)
		}
	}
	nrv.vectorsMutex.RUnlock()

	// Sort by confidence
	nrv.sortVectorsByConfidence(localVectors)

	return localVectors, nil
}

// CreateErrorNode records one sighting of a failure with no DVE submitter. It
// is SubmitErrorNode without attribution: a repeat of the same signature raises
// failure_count, and the node is returned. source records where the error was
// observed; it may be nil.
func (nrv *LocatorSystem) CreateErrorNode(errorType, description string, context map[string]interface{}, severity int, source *SourceRef) (*ErrorNode, error) {
	res, err := nrv.SubmitErrorNode(ErrorSubmission{
		ErrorType:   errorType,
		Description: description,
		Context:     context,
		Severity:    severity,
		Source:      source,
	})
	if err != nil {
		return nil, err
	}
	return res.Node, nil
}

// CreateSkillNode creates a new skill node
func (nrv *LocatorSystem) CreateSkillNode(skillType string, capabilities []string, requirements map[string]interface{}) (*SkillNode, error) {
	skillID := nrv.generateSkillID(skillType, capabilities)

	skillNode, err := newSkillNode(skillID, skillType, capabilities, requirements)
	if err != nil {
		return nil, err
	}

	// Store skill node
	nrv.skillsMutex.Lock()
	nrv.skillNodes[skillID] = skillNode
	nrv.skillsMutex.Unlock()

	// Create NRV for skill discovery
	coordinates := nrv.calculateSkillCoordinates(skillNode)
	metadata := map[string]interface{}{
		"node_type":    "skill",
		"skill_id":     skillID,
		"skill_type":   skillType,
		"capabilities": capabilities,
	}

	_, err = nrv.CreateVector(skillID, coordinates, metadata)
	if err != nil {
		log.Printf("Warning: Failed to create NRV for skill node: %v", err)
	}

	return skillNode, nil
}

// CreateSkillNodeWithID creates a skill node under a caller-supplied ID.
//
// KNIRVGRAPH's /graph/skills route derives a skill ID from the skill type and
// capabilities, which is fine for interactive registrations but discards the
// identity of a DRQ-mined skill: a mined skill's ID is derived from its
// resolved cluster and must stay stable so that the KNIRVGRAPH-side mint can
// be addressed (and rolled back) by ID after a failed on-chain mint. This
// variant preserves the caller's ID while sharing CreateSkillNode's storage
// and NRV bookkeeping. Creating the same ID twice is an explicit conflict
// rather than a silent overwrite.
func (nrv *LocatorSystem) CreateSkillNodeWithID(skillID, skillType string, capabilities []string, requirements map[string]interface{}) (*SkillNode, error) {
	if strings.TrimSpace(skillID) == "" {
		return nil, fmt.Errorf("skill id is required")
	}
	nrv.skillsMutex.RLock()
	_, exists := nrv.skillNodes[skillID]
	nrv.skillsMutex.RUnlock()
	if exists {
		return nil, fmt.Errorf("skill %s already exists", skillID)
	}

	skillNode, err := newSkillNode(skillID, skillType, capabilities, requirements)
	if err != nil {
		return nil, err
	}

	nrv.skillsMutex.Lock()
	nrv.skillNodes[skillID] = skillNode
	nrv.skillsMutex.Unlock()

	coordinates := nrv.calculateSkillCoordinates(skillNode)
	metadata := map[string]interface{}{
		"node_type":    "skill",
		"skill_id":     skillID,
		"skill_type":   skillType,
		"capabilities": capabilities,
	}
	if _, err := nrv.CreateVector(skillID, coordinates, metadata); err != nil {
		log.Printf("Warning: Failed to create NRV for skill node: %v", err)
	}

	return skillNode, nil
}

// GetSkillNode returns the skill node recorded under skillID.
func (nrv *LocatorSystem) GetSkillNode(skillID string) (*SkillNode, error) {
	nrv.skillsMutex.RLock()
	defer nrv.skillsMutex.RUnlock()
	node, ok := nrv.skillNodes[skillID]
	if !ok {
		return nil, fmt.Errorf("skill %s not found", skillID)
	}
	return node, nil
}

// HasSkillNode reports whether a skill node is currently recorded under skillID.
func (nrv *LocatorSystem) HasSkillNode(skillID string) bool {
	nrv.skillsMutex.RLock()
	defer nrv.skillsMutex.RUnlock()
	_, ok := nrv.skillNodes[skillID]
	return ok
}

// DeleteSkillNode removes a skill node from the store.
//
// It exists so an in-flight DRQ mint can be genuinely rolled back when a later
// step of the mint chain (KNIRVORACLE verification, KNIRVCHAIN canonical mint)
// fails; before this, "revert" had nothing real to revert.
func (nrv *LocatorSystem) DeleteSkillNode(skillID string) error {
	nrv.skillsMutex.Lock()
	defer nrv.skillsMutex.Unlock()
	if _, ok := nrv.skillNodes[skillID]; !ok {
		return fmt.Errorf("skill %s not found", skillID)
	}
	delete(nrv.skillNodes, skillID)
	return nil
}

// CreateContextNode creates a new context node (MCP server data → capability)
func (nrv *LocatorSystem) CreateContextNode(contextType, description string, schema map[string]interface{}, locationHints []string, gasFeeNRN uint64) (*ContextNode, error) {
	contextID := nrv.generateContextID(contextType, description)

	schemaStruct, err := skillRequirementsStruct(schema)
	if err != nil {
		return nil, err
	}
	contextNode := &ContextNode{
		Id:            contextID,
		ContextType:   contextType,
		Description:   description,
		Schema:        schemaStruct,
		LocationHints: locationHints,
		GasFeeNrn:     gasFeeNRN,
		Timestamp:     timestamppb.New(time.Now()),
		Status:        "pending",
	}

	// Store context node
	nrv.contextMutex.Lock()
	nrv.contextNodes[contextID] = contextNode
	nrv.contextMutex.Unlock()

	// Create NRV for context processing
	coordinates := nrv.calculateContextCoordinates(contextNode)
	metadata := map[string]interface{}{
		"node_type":      "context",
		"context_type":   contextType,
		"description":    description,
		"gas_fee_nrn":    gasFeeNRN,
		"transformation": "context_to_capability",
	}

	_, err = nrv.CreateVector(contextID, coordinates, metadata)
	if err != nil {
		log.Printf("Warning: Failed to create NRV for context node: %v", err)
	}

	return contextNode, nil
}

// CreateIdeaNode creates a new idea node (collaborative → property)
func (nrv *LocatorSystem) CreateIdeaNode(ideaType, description string, feasibilityData map[string]interface{}, owner IdeaOwnership) (*IdeaNode, error) {
	return nrv.createIdeaNodeWithID(nrv.generateIdeaID(ideaType, description), ideaType, description, feasibilityData, owner)
}

// createIdeaNodeWithID stores a new idea under ideaID. It refuses an ID that is
// already in use, so a record (including another owner's) is never overwritten.
// Idea-to-idea links are built only against the same owner's ideas.
func (nrv *LocatorSystem) createIdeaNodeWithID(ideaID, ideaType, description string, feasibilityData map[string]interface{}, owner IdeaOwnership) (*IdeaNode, error) {
	if err := owner.validate(); err != nil {
		return nil, err
	}

	feasibility, err := skillRequirementsStruct(feasibilityData)
	if err != nil {
		return nil, err
	}
	ideaNode := &IdeaNode{
		Id:              ideaID,
		IdeaType:        ideaType,
		Description:     description,
		FeasibilityData: feasibility,
		Timestamp:       timestamppb.New(time.Now()),
		Status:          "pending",
		OwnerCortexId:   owner.OwnerCortexID,
		RepoPath:        owner.RepoPath,
		Visibility:      owner.Visibility,
		Symbols:         append([]string(nil), owner.Symbols...),
		// T-348 / design §2.1: partition key and cross-device repo identity.
		CapturedByStemId: owner.CapturedByStemID,
		RepoId:           owner.RepoID,
	}

	// Embed outside the lock: providers can be slow. Nil vectors mean semantic matching is off.
	descVec, err := nrv.embedIdeaText(ideaNode.CapturedByStemId, ideaNode.OwnerCortexId, description)
	if err != nil {
		return nil, err
	}
	pathVec, err := nrv.embedIdeaText(ideaNode.CapturedByStemId, ideaNode.OwnerCortexId, ideaNode.RepoPath)
	if err != nil {
		return nil, err
	}

	// Store idea node. Refuse an existing ID; match only against the same owner's private ideas.
	nrv.ideaMutex.Lock()
	if _, exists := nrv.ideaNodes[ideaID]; exists {
		nrv.ideaMutex.Unlock()
		return nil, fmt.Errorf("idea %s already exists", ideaID)
	}
	var links []string
	var projects []*ProjectLink
	refused := 0
	if descVec != nil && ideaNode.Visibility == IdeaVisibilityPrivate {
		links, projects, refused, err = nrv.semanticMatchLocked(ideaNode, descVec, pathVec)
		if err != nil {
			nrv.ideaMutex.Unlock()
			return nil, err
		}
		ideaNode.SimilarIdeaIds = links
		ideaNode.ProjectLinks = projects
	}
	// T-348: persist before the record becomes visible. A failed write leaves no record in
	// memory, so a restart and the live node never disagree.
	if nrv.ideaStore != nil {
		if err := nrv.ideaStore.Put(ideaNode); err != nil {
			nrv.ideaMutex.Unlock()
			return nil, err
		}
	}
	nrv.ideaRefusals += refused
	if descVec != nil && ideaNode.Visibility == IdeaVisibilityPrivate {
		nrv.ideaVectors[ideaID] = descVec
	}
	nrv.ideaNodes[ideaID] = ideaNode
	nrv.ideaMutex.Unlock()

	// Create NRV for idea collaboration
	coordinates := nrv.calculateIdeaCoordinates(ideaNode)
	metadata := map[string]interface{}{
		"node_type":      "idea",
		"idea_type":      ideaType,
		"description":    description,
		"collaboration":  "open",
		"transformation": "idea_to_property",
	}

	_, err = nrv.CreateVector(ideaID, coordinates, metadata)
	if err != nil {
		log.Printf("Warning: Failed to create NRV for idea node: %v", err)
	}

	return ideaNode, nil
}

// GetSkillsForErrorType returns skills that can handle a specific error type
func (nrv *LocatorSystem) GetSkillsForErrorType(errorType string) ([]*SkillNode, error) {
	var matchingSkills []*SkillNode

	nrv.skillsMutex.RLock()
	for _, skill := range nrv.skillNodes {
		// Check if skill can handle this error type
		for _, capability := range skill.Capabilities {
			if capability == errorType || capability == "general" {
				matchingSkills = append(matchingSkills, skill)
				break
			}
		}
	}
	nrv.skillsMutex.RUnlock()

	return matchingSkills, nil
}

// GetAllVectors returns all vectors
func (nrv *LocatorSystem) GetAllVectors() []*ResolutionLocator {
	nrv.vectorsMutex.RLock()
	defer nrv.vectorsMutex.RUnlock()

	vectors := make([]*ResolutionLocator, 0, len(nrv.vectors))
	for _, vector := range nrv.vectors {
		vectors = append(vectors, vector)
	}

	return vectors
}

// GetAllErrorNodes returns all error nodes
func (nrv *LocatorSystem) GetAllErrorNodes() []*ErrorNode {
	nrv.errorsMutex.RLock()
	defer nrv.errorsMutex.RUnlock()

	errors := make([]*ErrorNode, 0, len(nrv.errorNodes))
	for _, errorNode := range nrv.errorNodes {
		errors = append(errors, errorNode)
	}

	return errors
}

// GetAllSkillNodes returns all skill nodes
func (nrv *LocatorSystem) GetAllSkillNodes() []*SkillNode {
	nrv.skillsMutex.RLock()
	defer nrv.skillsMutex.RUnlock()

	skills := make([]*SkillNode, 0, len(nrv.skillNodes))
	for _, skillNode := range nrv.skillNodes {
		skills = append(skills, skillNode)
	}

	return skills
}

// Helper methods
func (nrv *LocatorSystem) generateVectorID(targetHash string, coordinates []float64) string {
	data := fmt.Sprintf("%s:%v:%d", targetHash, coordinates, time.Now().UnixNano())
	hash := sha256.Sum256([]byte(data))
	return hex.EncodeToString(hash[:])
}

// generateErrorID derives the ErrorNode ID from the error signature. It reads
// no clock, so the same failure gets the same ID on every run (plan D5a.2).
func (nrv *LocatorSystem) generateErrorID(errorType, description string) string {
	return errorNodeIDForSignature(ErrorSignature(errorType, description))
}

func (nrv *LocatorSystem) generateSkillID(skillType string, capabilities []string) string {
	data := fmt.Sprintf("skill:%s:%v:%d", skillType, capabilities, time.Now().UnixNano())
	hash := sha256.Sum256([]byte(data))
	return hex.EncodeToString(hash[:])
}

func (nrv *LocatorSystem) generateContextID(contextType, description string) string {
	data := fmt.Sprintf("context:%s:%s:%d", contextType, description, time.Now().UnixNano())
	hash := sha256.Sum256([]byte(data))
	return hex.EncodeToString(hash[:])
}

// ideaIDGenerator produces the ID for a new idea. Tests replace it to force a collision.
var ideaIDGenerator = func(ideaType, description string) string {
	data := fmt.Sprintf("idea:%s:%s:%d", ideaType, description, time.Now().UnixNano())
	hash := sha256.Sum256([]byte(data))
	return hex.EncodeToString(hash[:])
}

// SetIdeaStore attaches the durable idea store and loads the records already in it. It
// refuses to attach when the node already holds ideas, so a store is never mixed with
// records it did not write. T-348 / design §2.3.
func (nrv *LocatorSystem) SetIdeaStore(store IdeaStore) error {
	if store == nil {
		return fmt.Errorf("idea store is required")
	}
	loaded, err := store.Load()
	if err != nil {
		return err
	}
	nrv.ideaMutex.Lock()
	defer nrv.ideaMutex.Unlock()
	if len(nrv.ideaNodes) != 0 {
		return fmt.Errorf("idea store must be attached before any idea is created")
	}
	for _, node := range loaded {
		if _, dup := nrv.ideaNodes[node.GetId()]; dup {
			return fmt.Errorf("idea store holds duplicate id %s", node.GetId())
		}
		nrv.ideaNodes[node.GetId()] = node
	}
	nrv.ideaStore = store
	return nil
}

func (nrv *LocatorSystem) generateIdeaID(ideaType, description string) string {
	return ideaIDGenerator(ideaType, description)
}

func (nrv *LocatorSystem) calculateErrorCoordinates(errorNode *ErrorNode) []float64 {
	// Calculate coordinates based on error characteristics
	return []float64{float64(errorNode.Severity), float64(len(errorNode.Description))}
}

func (nrv *LocatorSystem) calculateSkillCoordinates(skillNode *SkillNode) []float64 {
	// Calculate coordinates based on skill characteristics
	return []float64{float64(len(skillNode.Capabilities)), skillNode.GetRuntimePerformance().GetSuccessRate()}
}

func (nrv *LocatorSystem) calculateContextCoordinates(contextNode *ContextNode) []float64 {
	// Calculate coordinates based on context characteristics
	schemaComplexity := float64(len(contextNode.GetSchema().GetFields()))
	gasFeeNormalized := float64(contextNode.GetGasFeeNrn()) / 1000.0 // Normalize gas fee
	return []float64{schemaComplexity, gasFeeNormalized}
}

func (nrv *LocatorSystem) calculateIdeaCoordinates(ideaNode *IdeaNode) []float64 {
	// Calculate coordinates based on idea characteristics
	feasibilityComplexity := float64(len(ideaNode.GetFeasibilityData().GetFields()))
	collaborationPotential := 1.0 // Default high collaboration potential for new ideas
	return []float64{feasibilityComplexity, collaborationPotential}
}

// findResolutionPath attempts to find a resolution path for an error
func (nrv *LocatorSystem) findResolutionPath(errorNode *ErrorNode) (*ResolutionPath, error) {
	// Query for relevant skills that can resolve this error type
	skills, err := nrv.GetSkillsForErrorType(errorNode.ErrorType)
	if err != nil {
		return nil, err
	}

	if len(skills) == 0 {
		return nil, fmt.Errorf("no skills found for error type: %s", errorNode.ErrorType)
	}

	// Calculate resolution path
	var steps []*ResolutionStep
	totalConfidence := 0.0
	totalCost := 0.0

	for _, skill := range skills {
		step, err := NewResolutionStep("invoke_skill", map[string]interface{}{
			"skill_id": skill.GetId(),
			"context":  ErrorContextMap(errorNode),
		}, skill.GetId(), skill.GetValidation().GetValidationScore())
		if err != nil {
			return nil, fmt.Errorf("build resolution step for skill %s: %w", skill.GetId(), err)
		}

		steps = append(steps, &step)
		totalConfidence += skill.GetValidation().GetValidationScore()
		totalCost += nrv.estimateSkillCost(skill)
	}

	avgConfidence := totalConfidence / float64(len(skills))

	return &ResolutionPath{
		Steps:         steps,
		Confidence:    float32(avgConfidence),
		EstimatedCost: float32(totalCost),
	}, nil
}

// processVectorUpdates processes vector updates in the background
func (nrv *LocatorSystem) processVectorUpdates() {
	for {
		select {
		case update := <-nrv.updateChannel:
			switch update.Operation {
			case "create":
				log.Printf("Processing vector creation: %s", update.Vector.ID)
			case "update":
				log.Printf("Processing vector update: %s", update.Vector.ID)
			case "validate":
				log.Printf("Processing vector validation: %s", update.Vector.ID)
				nrv.validateVector(update.Vector)
			}
		case <-nrv.ctx.Done():
			return
		}
	}
}

// validateVector validates a vector
func (nrv *LocatorSystem) validateVector(vector *ResolutionLocator) {
	// Implement vector validation logic
	if len(vector.Signatures) > 0 {
		vector.Confidence = math.Min(vector.Confidence*1.1, 1.0)
	}
}

// periodicVectorMaintenance performs periodic maintenance tasks
func (nrv *LocatorSystem) periodicVectorMaintenance() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			nrv.cleanupExpiredVectors()
			nrv.updateVectorConfidences()
		case <-nrv.ctx.Done():
			return
		}
	}
}

// signVector signs a vector (placeholder implementation)
func (nrv *LocatorSystem) signVector(vector *ResolutionLocator) ([]byte, error) {
	// Implement vector signing
	data, err := json.Marshal(vector)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(data)
	return hash[:], nil
}

// sortVectorsByConfidence sorts vectors by confidence in descending order
func (nrv *LocatorSystem) sortVectorsByConfidence(vectors []*ResolutionLocator) {
	// Simple bubble sort for now
	n := len(vectors)
	for i := 0; i < n-1; i++ {
		for j := 0; j < n-i-1; j++ {
			if vectors[j].Confidence < vectors[j+1].Confidence {
				vectors[j], vectors[j+1] = vectors[j+1], vectors[j]
			}
		}
	}
}

// estimateSkillCost estimates the cost of invoking a skill
func (nrv *LocatorSystem) estimateSkillCost(skill *SkillNode) float64 {
	// Base cost calculation
	baseCost := 1.0

	// Adjust based on performance metrics
	if rate := skill.GetRuntimePerformance().GetSuccessRate(); rate > 0 {
		baseCost = baseCost / rate
	}

	return baseCost
}

// cleanupExpiredVectors removes expired vectors
func (nrv *LocatorSystem) cleanupExpiredVectors() {
	nrv.vectorsMutex.Lock()
	defer nrv.vectorsMutex.Unlock()

	now := time.Now()
	for id, vector := range nrv.vectors {
		if now.Sub(vector.Timestamp) > nrv.config.VectorTTL {
			delete(nrv.vectors, id)
			log.Printf("Cleaned up expired vector: %s", id)
		}
	}
}

// updateVectorConfidences updates vector confidences based on age
func (nrv *LocatorSystem) updateVectorConfidences() {
	nrv.vectorsMutex.Lock()
	defer nrv.vectorsMutex.Unlock()

	for _, vector := range nrv.vectors {
		// Apply confidence decay over time
		vector.Confidence *= nrv.config.ConfidenceDecay
	}
}

// GetContextNode returns a context node by ID.
func (nrv *LocatorSystem) GetContextNode(id string) (*ContextNode, bool) {
	nrv.contextMutex.RLock()
	defer nrv.contextMutex.RUnlock()
	node, ok := nrv.contextNodes[id]
	return node, ok
}

// GetAllContextNodes returns every context node, newest first.
func (nrv *LocatorSystem) GetAllContextNodes() []*ContextNode {
	nrv.contextMutex.RLock()
	out := make([]*ContextNode, 0, len(nrv.contextNodes))
	for _, node := range nrv.contextNodes {
		out = append(out, node)
	}
	nrv.contextMutex.RUnlock()
	sort.Slice(out, func(i, j int) bool { return timeOrZero(out[i].GetTimestamp()).After(timeOrZero(out[j].GetTimestamp())) })
	return out
}
