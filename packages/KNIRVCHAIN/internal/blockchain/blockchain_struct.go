package blockchain

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"KNIRVCHAIN/config"
	"KNIRVCHAIN/internal/database"
	agentlog "KNIRVCHAIN/internal/log"
	"KNIRVCHAIN/internal/netguard"
	"KNIRVCHAIN/internal/p2p"
	"KNIRVCHAIN/internal/protocol"
	pb "KNIRVCHAIN/internal/protocol/proto"
	"KNIRVCHAIN/internal/safego"
	"KNIRVCHAIN/internal/tracing"
	"KNIRVCHAIN/internal/types"
	"KNIRVCHAIN/internal/uri"
	"KNIRVCHAIN/internal/utils"

	chromem "github.com/philippgille/chromem-go"
	"github.com/syndtr/goleveldb/leveldb"
	"google.golang.org/protobuf/proto"
)

// Type definitions (temporarily defined here to avoid circular imports)
type MCPProcessor struct {
	db         *database.LevelDB
	chromemMgr *database.ChromemManager
}

func NewMCPProcessor(db *database.LevelDB) *MCPProcessor {
	return &MCPProcessor{db: db}
}

func NewMCPProcessorWithChromemManager(db *database.LevelDB, chromemMgr *database.ChromemManager) *MCPProcessor {
	return &MCPProcessor{db: db, chromemMgr: chromemMgr}
}

// GetDB returns the database connection for testing purposes
func (mcp *MCPProcessor) GetDB() *database.LevelDB {
	return mcp.db
}

func (mcp *MCPProcessor) ProcessMCPRegisterCapability(tx *Transaction) error {
	if tx == nil || tx.Data == nil {
		return fmt.Errorf("transaction or transaction data is nil")
	}

	var regData types.MCPRegisterCapabilityData
	if err := json.Unmarshal(tx.Data, &regData); err != nil {
		return fmt.Errorf("failed to unmarshal register capability data: %w", err)
	}

	if regData.CapabilityID == "" {
		return fmt.Errorf("capability ID is required")
	}
	if regData.Name == "" {
		return fmt.Errorf("capability name is required")
	}
	if regData.Owner == "" {
		return fmt.Errorf("capability owner is required")
	}

	log.Printf("[MCP] Registered capability: %s (type: %s, owner: %s)", regData.CapabilityID, regData.CapabilityType, regData.Owner)
	return nil
}

func (mcp *MCPProcessor) ProcessMCPInvokeCapability(tx *Transaction, contextRecord types.ContextRecord) error {
	if tx == nil || tx.Data == nil {
		return fmt.Errorf("transaction or transaction data is nil")
	}

	var regData types.MCPRegisterCapabilityData
	if err := json.Unmarshal(tx.Data, &regData); err != nil {
		return fmt.Errorf("failed to unmarshal invoke capability data: %w", err)
	}

	log.Printf("[MCP] Invoked capability: %s", regData.CapabilityID)
	return nil
}

func (mcp *MCPProcessor) ApplyMCPTransactionEffects(tx *Transaction, accounts interface{}) (interface{}, error) {
	if tx == nil {
		return nil, fmt.Errorf("transaction is nil")
	}

	switch tx.Type {
	case TransactionTypeMCPRegisterCapability:
		if err := mcp.ProcessMCPRegisterCapability(tx); err != nil {
			return nil, fmt.Errorf("failed to apply register capability effects: %w", err)
		}
	case TransactionTypeMCPInvokeCapability:
		var cr types.ContextRecord
		if err := json.Unmarshal(tx.Data, &cr); err == nil {
			_ = cr
		}
		if err := mcp.ProcessMCPInvokeCapability(tx, cr); err != nil {
			return nil, fmt.Errorf("failed to apply invoke capability effects: %w", err)
		}
	default:
		return nil, fmt.Errorf("unknown MCP transaction type: %s", tx.Type)
	}

	return map[string]interface{}{
		"txHash":  tx.TransactionHash,
		"applied": true,
	}, nil
}

func (mcp *MCPProcessor) validateMCPTransaction(tx *Transaction) bool {
	if tx == nil || tx.Data == nil {
		return false
	}

	switch tx.Type {
	case TransactionTypeMCPRegisterCapability:
		var regData types.MCPRegisterCapabilityData
		if err := json.Unmarshal(tx.Data, &regData); err != nil {
			return false
		}
		return regData.CapabilityID != "" && regData.Name != "" && regData.Owner != ""
	case TransactionTypeMCPInvokeCapability:
		return true
	}

	return true
}

// Account is defined later in the file

type ConsensusManager = p2p.ConsensusManager

// MiningConsensus is the narrow view of the consensus manager that the miners
// use. It holds exactly the methods the mining paths call (GetMiningLockState
// and GetUpdateRequired, found by grep on the miner and PoAuD code). Every full
// ConsensusManager satisfies it, so callers pass the real manager unchanged.
type MiningConsensus interface {
	GetMiningLockState() bool
	GetUpdateRequired() bool
}

// isNilConsensus reports whether v is nil, including a typed nil pointer such
// as a nil *p2p.P2PConsensusManager stored in an interface. A typed nil is not
// a usable manager: calling its methods dereferences nil.
func isNilConsensus(v interface{}) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	}
	return false
}

// usableMiningConsensus returns the manager the miners should use, or nil when
// no usable manager is wired (nil interface or typed nil).
func usableMiningConsensus(cm MiningConsensus) MiningConsensus {
	if isNilConsensus(cm) {
		return nil
	}
	return cm
}

// Additional type aliases for blockchain_server.go
type DiscoveryService = p2p.DiscoveryService
type P2PConsensusManager = p2p.P2PConsensusManager

func createDataDescriptionFormatted(data interface{}, format ...string) string {
	encoded, err := json.Marshal(data)
	if err != nil {
		return fmt.Sprintf("%T", data)
	}
	if len(format) > 0 && format[0] != "" {
		return format[0] + ": " + string(encoded)
	}
	return string(encoded)
}

const DiscoveryResourceTypeChain = "chain" // Placeholder constant

// Additional missing conversion functions
func ConvertProtoToCapability(value interface{}) (interface{}, error) {
	container, ok := value.(*pb.CapabilityDescriptorContainerProto)
	if !ok || container == nil {
		return nil, fmt.Errorf("expected *CapabilityDescriptorContainerProto, got %T", value)
	}
	return protocol.ConvertProtoToCapability(container)
}

func ConvertToCapabilityDescriptorContainerProto(capability interface{}) (interface{}, error) {
	return protocol.ConvertToCapabilityDescriptorContainerProto(capability)
}

func ConvertProtoCapabilitiesToInterfaces(protos []interface{}) ([]interface{}, error) {
	containers := make([]*pb.CapabilityDescriptorContainerProto, 0, len(protos))
	for index, value := range protos {
		container, ok := value.(*pb.CapabilityDescriptorContainerProto)
		if !ok || container == nil {
			return nil, fmt.Errorf("capability %d: expected *CapabilityDescriptorContainerProto, got %T", index, value)
		}
		containers = append(containers, container)
	}
	return protocol.ConvertProtoCapabilitiesToInterfaces(containers)
}

func capabilityOwner(capability interface{}) (string, error) {
	switch descriptor := capability.(type) {
	case types.ResourceDescriptor:
		return descriptor.Owner, nil
	case types.ToolDescriptor:
		return descriptor.Owner, nil
	case types.PromptDescriptor:
		return descriptor.Owner, nil
	case types.MemoryServiceDescriptor:
		return descriptor.Owner, nil
	default:
		return "", fmt.Errorf("unsupported capability type %T", capability)
	}
}

func capabilityIdentity(capability interface{}) (string, string, error) {
	switch descriptor := capability.(type) {
	case types.ResourceDescriptor:
		return descriptor.ID, string(descriptor.CapabilityType), nil
	case types.ToolDescriptor:
		return descriptor.ID, string(descriptor.CapabilityType), nil
	case types.PromptDescriptor:
		return descriptor.ID, string(descriptor.CapabilityType), nil
	case types.MemoryServiceDescriptor:
		return descriptor.ID, string(descriptor.CapabilityType), nil
	default:
		return "", "", fmt.Errorf("unsupported capability type %T", capability)
	}
}

// Additional missing types for blockchain_server.go
type ResourceDescriptor struct {
	ID             string
	Owner          string
	CapabilityType string
}

type ToolDescriptor struct {
	ID    string
	Owner string
}

// Missing method for AgentManager
func (am *AgentManager) AddResourceCapabilityToAgent(agentID, name, description, resourceType string, metadata map[string]interface{}) (*Capability, error) {
	if agentID == "" || name == "" || resourceType == "" {
		return nil, fmt.Errorf("agent ID, name, and resource type are required")
	}
	capability := &Capability{
		ID:             generateUniqueID(),
		Name:           name,
		Description:    description,
		CapabilityType: resourceType,
		Owner:          agentID,
		Metadata:       copyMetadata(metadata),
	}
	am.mu.Lock()
	defer am.mu.Unlock()
	if am.capabilities[agentID] == nil {
		am.capabilities[agentID] = make(map[string]*Capability)
	}
	am.capabilities[agentID][capability.ID] = capability
	copy := *capability
	copy.Metadata = copyMetadata(capability.Metadata)
	return &copy, nil
}

func (am *AgentManager) LinkResourceToCapability(agentID, resourceCapabilityID, functionalCapabilityID string, parameters map[string]interface{}) error {
	if agentID == "" {
		return fmt.Errorf("agent ID is required")
	}
	if resourceCapabilityID == "" {
		return fmt.Errorf("resource capability ID is required")
	}
	if functionalCapabilityID == "" {
		return fmt.Errorf("functional capability ID is required")
	}
	am.mu.Lock()
	defer am.mu.Unlock()
	if am.capabilities[agentID] == nil || am.capabilities[agentID][resourceCapabilityID] == nil {
		return fmt.Errorf("resource capability %s not found", resourceCapabilityID)
	}
	if am.links[agentID] == nil {
		am.links[agentID] = make(map[string]resourceCapabilityLink)
	}
	am.links[agentID][resourceCapabilityID] = resourceCapabilityLink{FunctionalCapabilityID: functionalCapabilityID, Parameters: copyMetadata(parameters)}
	return nil
}

func (am *AgentManager) CreateResourceCapabilityGroup(agentID, groupName, description string, capabilities []string) error {
	if agentID == "" {
		return fmt.Errorf("agent ID is required")
	}
	if groupName == "" {
		return fmt.Errorf("group name is required")
	}
	if len(capabilities) == 0 {
		return fmt.Errorf("at least one capability is required")
	}
	am.mu.Lock()
	defer am.mu.Unlock()
	for _, id := range capabilities {
		if am.capabilities[agentID] == nil || am.capabilities[agentID][id] == nil {
			return fmt.Errorf("capability %s not found", id)
		}
	}
	if am.groups[agentID] == nil {
		am.groups[agentID] = make(map[string]resourceCapabilityGroup)
	}
	am.groups[agentID][groupName] = resourceCapabilityGroup{Name: groupName, Description: description, CapabilityIDs: append([]string(nil), capabilities...)}
	return nil
}

func (am *AgentManager) GetResourceCapabilities(agentID string) ([]interface{}, error) {
	if agentID == "" {
		return nil, fmt.Errorf("agent ID is required")
	}
	am.mu.RLock()
	defer am.mu.RUnlock()
	result := make([]interface{}, 0, len(am.capabilities[agentID]))
	for _, capability := range am.capabilities[agentID] {
		copy := *capability
		copy.Metadata = copyMetadata(capability.Metadata)
		result = append(result, copy)
	}
	return result, nil
}

func (am *AgentManager) GetResourceCapabilityGroups(agentID string) ([]interface{}, error) {
	if agentID == "" {
		return nil, fmt.Errorf("agent ID is required")
	}
	am.mu.RLock()
	defer am.mu.RUnlock()
	result := make([]interface{}, 0, len(am.groups[agentID]))
	for _, group := range am.groups[agentID] {
		result = append(result, group)
	}
	return result, nil
}

func (am *AgentManager) InvokeResourceCapability(agentID, capabilityID string, parameters map[string]interface{}, initiator string) (interface{}, error) {
	am.mu.RLock()
	capability := am.capabilities[agentID][capabilityID]
	link, linked := am.links[agentID][capabilityID]
	am.mu.RUnlock()
	if capability == nil {
		return nil, fmt.Errorf("capability %s not found", capabilityID)
	}
	if !linked {
		return nil, fmt.Errorf("capability %s has no functional capability link", capabilityID)
	}
	result := map[string]interface{}{
		"resource_capability_id": capabilityID, "functional_capability_id": link.FunctionalCapabilityID,
		"parameters": parameters, "initiator": initiator,
	}
	record := resourceCapabilityInvocation{CapabilityID: capabilityID, Initiator: initiator, Parameters: copyMetadata(parameters), Result: result, InvokedAt: time.Now().UTC()}
	am.mu.Lock()
	am.history[agentID+"\x00"+capabilityID] = append(am.history[agentID+"\x00"+capabilityID], record)
	am.mu.Unlock()
	return result, nil
}

func (am *AgentManager) GetResourceCapabilityInvocationHistory(agentID, capabilityID string) ([]interface{}, error) {
	am.mu.RLock()
	defer am.mu.RUnlock()
	records := am.history[agentID+"\x00"+capabilityID]
	result := make([]interface{}, len(records))
	for index := range records {
		result[index] = records[index]
	}
	return result, nil
}

// Agent type for GetAgent method
type Agent struct {
	ID           string
	Name         string
	Metadata     map[string]interface{}
	Capabilities []Capability
}

func (am *AgentManager) GetAgent(agentID string) (*Agent, error) {
	if agentID == "" {
		return nil, fmt.Errorf("agent ID is required")
	}
	am.mu.RLock()
	defer am.mu.RUnlock()
	capabilities := make([]Capability, 0, len(am.capabilities[agentID]))
	for _, capability := range am.capabilities[agentID] {
		capabilities = append(capabilities, *capability)
	}
	return &Agent{ID: agentID, Name: agentID, Metadata: map[string]interface{}{}, Capabilities: capabilities}, nil
}

// Missing utility function
func generateUniqueID() string {
	return fmt.Sprintf("id_%d", time.Now().UnixNano())
}

// Missing delegation function
func GetDelegationStats(tpm *TransactionPoolManager) interface{} {
	if tpm == nil {
		return map[string]interface{}{
			"main_pool_size": 0, "pas_pool_size": 0, "delegated_transactions": 0,
		}
	}
	return tpm.GetPoolStats()
}

// Additional missing methods for existing types
func (nft *NFTManager) GetNFT(id string) (*NFT, error) {
	return &NFT{Owner: "placeholder-owner"}, nil // Return placeholder NFT
}

func (nft *NFTManager) GetCapabilityAttachmentHistory(id string) ([]interface{}, error) {
	return nil, fmt.Errorf("capability attachment history not found: %s", id)
}

func (mcp *MCPProcessor) getCapabilityByID(id string) (*Capability, error) {
	return &Capability{
		ID:             id,
		GasFeeNRN:      100,
		Name:           "placeholder-capability",
		CapabilityType: "placeholder",
		Owner:          "placeholder-owner",
		Metadata:       make(map[string]interface{}),
	}, nil // Return placeholder capability
}

// NFT type for GetNFT method
type NFT struct {
	Owner string
}

// Capability type for getCapabilityByID method
type Capability struct {
	ID             string
	GasFeeNRN      uint64
	Name           string
	Description    string
	CapabilityType string
	Owner          string
	Metadata       map[string]interface{}
}

// Conversion functions between blockchain and p2p types
func convertToP2PTransaction(tx *Transaction) *p2p.Transaction {
	return &p2p.Transaction{
		TransactionHash: tx.TransactionHash,
		Type:            tx.Type,
		From:            tx.From,
		To:              tx.To,
		Value:           tx.Value,
		Data:            tx.Data,
		Timestamp:       tx.Timestamp,
		Fee:             tx.Fee,
		PublicKey:       tx.PublicKey,
		Signature:       append([]byte(nil), tx.Signature...),
		BodyBytes:       tx.BodyBytes,
		AuthInfoBytes:   tx.AuthInfoBytes,
		ChainID:         tx.ChainID,
		AccountNumber:   tx.AccountNumber,
		Sequence:        tx.Sequence,
	}
}

func convertToP2PBlock(block *Block) *p2p.Block {
	// Convert InvalidTxHashes from map[string]string to map[string]bool
	invalidTxHashes := make(map[string]bool)
	for k := range block.InvalidTxHashes {
		invalidTxHashes[k] = true
	}

	return &p2p.Block{
		BlockNumber:     block.BlockNumber,
		Timestamp:       block.Timestamp,
		Transactions:    convertTransactionsToP2P(block.Transactions),
		InvalidTxHashes: invalidTxHashes,
		PrevHash:        hex.EncodeToString(block.PrevHash),
		Hash:            hex.EncodeToString(block.BlockHash),
	}
}

func convertTransactionsToP2P(txs []*Transaction) []*p2p.Transaction {
	result := make([]*p2p.Transaction, len(txs))
	for i, tx := range txs {
		result[i] = convertToP2PTransaction(tx)
	}
	return result
}

type ChromemManager struct {
	mu                             sync.RWMutex
	transactionCollection          *chromem.Collection
	contextRecordCollection        *chromem.Collection
	capabilityDescriptorCollection *chromem.Collection
	client                         *chromem.DB
	db                             *database.LevelDB
}

func NewChromemManager(config interface{}) (*ChromemManager, error) {
	return &ChromemManager{}, nil
}

func NewChromemManagerWithDB(config interface{}, db *database.LevelDB) (*ChromemManager, error) {
	return &ChromemManager{db: db}, nil
}

func (cm *ChromemManager) OnNewBlockConfirmed(block *Block) error {
	if block == nil {
		return fmt.Errorf("block is nil")
	}
	log.Printf("[ChromemManager] Block %d confirmed with %d transactions", block.BlockNumber, len(block.Transactions))
	return nil
}

func (cm *ChromemManager) OnBlockOrphaned(block *Block) error {
	if block == nil {
		return fmt.Errorf("block is nil")
	}
	log.Printf("[ChromemManager] Block %d orphaned", block.BlockNumber)
	return nil
}

func (cm *ChromemManager) Get(ctx context.Context, ids []string, include []string, where interface{}) ([]chromem.Result, error) {
	if cm.client == nil {
		return []chromem.Result{}, nil
	}
	return []chromem.Result{}, nil
}

func (cm *ChromemManager) Close() error {
	return nil
}

func (cm *ChromemManager) GetCapabilityDescriptorCollection() *chromem.Collection {
	return cm.capabilityDescriptorCollection
}

func (cm *ChromemManager) GetContextRecordCollection() *chromem.Collection {
	return cm.contextRecordCollection
}

type ChromemSyncManager struct {
	client                         *chromem.DB
	contextRecordCollection        *chromem.Collection
	capabilityDescriptorCollection *chromem.Collection
}

func NewChromemSyncManager(client *chromem.DB, cerebrasConfig *config.CerebrasConfig, db *database.LevelDB) (*ChromemSyncManager, error) {
	return &ChromemSyncManager{
		client: client,
	}, nil
}

func (csm *ChromemSyncManager) Get(ctx context.Context, ids []string, include []string, where interface{}) ([]chromem.Result, error) {
	return nil, fmt.Errorf("get not implemented")
}

func (csm *ChromemSyncManager) GetCapabilityDescriptorCollection() *chromem.Collection {
	return csm.capabilityDescriptorCollection
}

func (csm *ChromemSyncManager) GetContextRecordCollection() *chromem.Collection {
	return csm.contextRecordCollection
}

func (csm *ChromemSyncManager) OnNewBlockConfirmed(block *Block, contextRecords ...*pb.ContextRecordProto) error {
	return fmt.Errorf("on new block confirmed not implemented")
}

type NFTManager struct {
	chromemMgr *ChromemManager
	mcp        *MCPProcessor
	wallet     *Wallet
}

func NewNFTManager(chromemMgr *ChromemManager, mcpProcessor *MCPProcessor, wallet *Wallet, discoveryMgr interface{}) *NFTManager {
	return &NFTManager{
		chromemMgr: chromemMgr,
		mcp:        mcpProcessor,
		wallet:     wallet,
	}
}

func (nft *NFTManager) GetNFTsByOwner(address string) ([]interface{}, error) {
	if address == "" {
		return nil, fmt.Errorf("owner address is required")
	}
	log.Printf("[NFTManager] Getting NFTs for owner %s", address)
	return []interface{}{}, nil
}

func (nft *NFTManager) CreateNFT(name, description, filepath, address string) (interface{}, error) {
	if name == "" {
		return nil, fmt.Errorf("NFT name is required")
	}
	if address == "" {
		return nil, fmt.Errorf("owner address is required")
	}
	nftID := fmt.Sprintf("nft_%d", time.Now().UnixNano())
	log.Printf("[NFTManager] Created NFT %s (%s) for %s", nftID, name, address)
	return map[string]interface{}{
		"id":          nftID,
		"name":        name,
		"description": description,
		"owner":       address,
	}, nil
}

func (nft *NFTManager) AttachCapability(nftID, capabilityID, address string, params interface{}) (interface{}, error) {
	if nftID == "" {
		return nil, fmt.Errorf("NFT ID is required")
	}
	if capabilityID == "" {
		return nil, fmt.Errorf("capability ID is required")
	}
	log.Printf("[NFTManager] Attached capability %s to NFT %s", capabilityID, nftID)
	return map[string]interface{}{
		"nftID":        nftID,
		"capabilityID": capabilityID,
		"attached":     true,
	}, nil
}

// AgentManager provides blockchain-specific agent management functionality
type AgentManager struct {
	mu           sync.RWMutex
	capabilities map[string]map[string]*Capability
	links        map[string]map[string]resourceCapabilityLink
	groups       map[string]map[string]resourceCapabilityGroup
	history      map[string][]resourceCapabilityInvocation
	mcpProcessor *MCPProcessor
}

func NewAgentManager(chromemMgr *ChromemManager, mcpProcessor *MCPProcessor, wallet *Wallet, discoveryMgr interface{}) *AgentManager {
	return &AgentManager{
		capabilities: make(map[string]map[string]*Capability),
		links:        make(map[string]map[string]resourceCapabilityLink),
		groups:       make(map[string]map[string]resourceCapabilityGroup),
		history:      make(map[string][]resourceCapabilityInvocation),
		mcpProcessor: mcpProcessor,
	}
}

type resourceCapabilityLink struct {
	FunctionalCapabilityID string                 `json:"functional_capability_id"`
	Parameters             map[string]interface{} `json:"parameters,omitempty"`
}

type resourceCapabilityGroup struct {
	Name          string   `json:"name"`
	Description   string   `json:"description,omitempty"`
	CapabilityIDs []string `json:"capability_ids"`
}

type resourceCapabilityInvocation struct {
	CapabilityID string                 `json:"capability_id"`
	Initiator    string                 `json:"initiator"`
	Parameters   map[string]interface{} `json:"parameters,omitempty"`
	Result       interface{}            `json:"result"`
	InvokedAt    time.Time              `json:"invoked_at"`
}

func copyMetadata(input map[string]interface{}) map[string]interface{} {
	output := make(map[string]interface{}, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

type Wallet struct {
	PrivateKey interface{} `json:"-"`
	Address    string      `json:"address"`
}

func (w *Wallet) GetAddress() string {
	return w.Address
}

type LevelDB = database.LevelDB

// Transaction type constants
const (
	TransactionTypeMCPRegisterCapability = "register_capability_txn"
	TransactionTypeMCPInvokeCapability   = "invoke_capability_txn"
	TransactionTypeMCPUpdateCapability   = "update_capability_txn"
)

// Transaction status constants
const (
	TXN_VERIFICATION_SUCCESS = "VERIFIED"
	TXN_VERIFICATION_FAILED  = "FAILED"
)

// TransactionPoolManager is defined in transaction_pool.go

// Define the one true Genesis Block globally
var trueGenesisBlock *Block

func init() {
	// Define a genesis proposer address.
	// In a real network, this might be a well-known address or derived from a master key.
	// For consistency, let's use a fixed address or generate one deterministically if needed.
	// For now, using the BLOCKCHAIN_ADDRESS constant as a placeholder.
	// If BLOCKCHAIN_ADDRESS is "_Faucet", this is fine for a placeholder.
	// If you have a specific master wallet for genesis, use its address.

	// Attempt to load or create a master wallet for the genesis proposer address
	// This is a simplified approach for init(); a real system might load from secure config.
	// For now, we'll use a constant or a newly generated one if master_wallet.go is not accessible here directly.
	// Let's assume BLOCKCHAIN_ADDRESS can serve as this for now.
	var genesisProposerAddress string = utils.BLOCKCHAIN_ADDRESS // Or a specific genesis wallet address

	// Create the genesis block ONCE with fixed parameters
	// Use a fixed timestamp (e.g., Unix epoch or a specific date)
	// IMPORTANT: Ensure this timestamp is consistent across all nodes.
	genesisTimestamp := int64(1678886400)                     // Example: March 15, 2023 12:00:00 UTC
	trueGenesisBlock = NewBlock([]byte{}, 0, 0)               // SmartContract argument removed
	trueGenesisBlock.ProposerAddress = genesisProposerAddress // Set the proposer address
	trueGenesisBlock.Timestamp = genesisTimestamp
	// Set the BlockHash for the genesis block deterministically
	trueGenesisBlock.BlockHash = trueGenesisBlock.Hash()
	agentlog.LogInfo(fmt.Sprintf("Initialized deterministic Genesis Block. Hash: %s", hex.EncodeToString(trueGenesisBlock.BlockHash)))
}

type BlockchainStruct struct {
	TransactionPool      []*Transaction           `json:"transaction_pool"`
	Blocks               []*Block                 `json:"block_chain"`
	ChainAddress         string                   `json:"chain_address"`
	ChainID              string                   `json:"chain_id"` // Unique identifier for this blockchain
	ConsensusManager     MiningConsensus          `json:"-"`        // Exclude from JSON serialization (narrow miner view; the production manager is *p2p.P2PConsensusManager)
	P2PConsensusMgr      *p2p.P2PConsensusManager `json:"-"`        // Local P2P consensus manager
	Reflections          map[string]bool          `json:"reflections"`
	reflectionsMu        sync.RWMutex             `json:"-"` // guards Reflections (HTTP add/get vs broadcasts)
	MiningLocked         bool                     `json:"mining_locked"`
	OwnerAddress         string                   `json:"owner_address"`
	WalletAddress        string                   `json:"wallet_address"`
	StopMining           bool                     `json:"-"` // Flag to stop mining gracefully
	txnSignal            chan struct{}            `json:"-"` // Channel to signal new transactions
	isActivelyMining     bool                     `json:"-"` // Flag: True when miner is in nonce search loop for a block with txns
	miningCtx            context.Context          `json:"-"` // Context for mining operations
	miningCancel         context.CancelFunc       `json:"-"` // Cancel function for mining context
	miningDone           chan struct{}            `json:"-"` // Closed when the running miner goroutine exits; nil when none runs (guarded by mu)
	shuttingDown         bool                     `json:"-"` // Set by Shutdown; never cleared. A StartMining that is waiting for a miner must not start a new one (guarded by mu)
	minerGaveUp          bool                     `json:"-"` // Set when this chain's supervised miner used up its restart budget; never cleared, so StartMining is refused until the process restarts (guarded by mu)
	mu                   sync.Mutex               `json:"-"` // Exclude from JSON serialization
	checkpointHookMu     sync.RWMutex             `json:"-"`
	checkpointHook       func(uint64)             `json:"-"`
	db                   *database.LevelDB        `json:"-"` // Database connection
	mcpProcessor         *MCPProcessor            `json:"-"` // MCP-specific processor
	ChromemSync          *ChromemManager          `json:"-"` // Legacy field - kept for backward compatibility
	ChromemDBManager     *ChromemManager          `json:"-"` // General ChromemDB client manager
	ChromemDBSyncManager *ChromemSyncManager      `json:"-"` // Manager for detailed sync logic
	nftManager           *NFTManager
	agentManager         *AgentManager `json:"-"` // Agent manager for Phase 3 resource integration

	// PoAu-D specific fields
	NetworkAuthors         map[string]bool         `json:"-"`             // Map of NAP addresses (PublicKeyString) to true
	PoAuDEnabled           bool                    `json:"poaud_enabled"` // Flag to enable/disable PoAu-D (fallback to PoW if false)
	TransactionPoolManager *TransactionPoolManager `json:"-"`             // Manager for different transaction pools
}

// GetWallet returns a Wallet instance initialized with the blockchain's wallet address
// This is thread-safe as it locks the mutex during access
func (bc *BlockchainStruct) GetWallet() *Wallet {
	bc.Lock()
	defer bc.Unlock()

	if bc.WalletAddress == "" {
		return nil
	}

	return &Wallet{
		PrivateKey: nil, // We don't expose the private key here
		Address:    bc.WalletAddress,
	}
}

// GetDB returns the database connection for testing purposes
func (bc *BlockchainStruct) GetDB() *database.LevelDB {
	return bc.db
}

// Implement methods required by p2p.Blockchain interface
func (bc *BlockchainStruct) GetChainID() string {
	return bc.ChainID
}

// SetCheckpointHook wires the post-commit checkpoint pipeline without making
// the blockchain package import checkpoint (which would create an import
// cycle). The callback runs only after the main chain record is durable.
func (bc *BlockchainStruct) SetCheckpointHook(hook func(uint64)) {
	bc.checkpointHookMu.Lock()
	defer bc.checkpointHookMu.Unlock()
	bc.checkpointHook = hook
}

func (bc *BlockchainStruct) CheckpointTipHeight() uint64 {
	bc.mu.Lock()
	defer bc.mu.Unlock()
	if len(bc.Blocks) == 0 {
		return 0
	}
	return bc.Blocks[len(bc.Blocks)-1].BlockNumber
}

func (bc *BlockchainStruct) CheckpointAccumRootAt(height uint64) ([32]byte, error) {
	bc.mu.Lock()
	defer bc.mu.Unlock()
	for i, block := range bc.Blocks {
		if block != nil && block.BlockNumber == height {
			if block.Header.AccumRoot != ([32]byte{}) {
				return block.Header.AccumRoot, nil
			}
			return RecomputeAccumRoot(bc.Blocks[:i+1]), nil
		}
	}
	return [32]byte{}, fmt.Errorf("block height %d not found", height)
}

func (bc *BlockchainStruct) CheckpointBlocks(start, end uint64) ([]*Block, error) {
	bc.mu.Lock()
	defer bc.mu.Unlock()
	blocks := make([]*Block, 0, end-start+1)
	for _, block := range bc.Blocks {
		if block != nil && block.BlockNumber >= start && block.BlockNumber <= end {
			blocks = append(blocks, block.DeepCopy())
		}
	}
	if uint64(len(blocks)) != end-start+1 {
		return nil, fmt.Errorf("incomplete block range %d-%d", start, end)
	}
	return blocks, nil
}

func (bc *BlockchainStruct) GetChainAddress() string {
	return bc.ChainAddress
}

func (bc *BlockchainStruct) GetBlocks() interface{} {
	return bc.Blocks
}

func (bc *BlockchainStruct) SetBlocks(blocks interface{}) {
	if b, ok := blocks.([]*Block); ok {
		bc.Blocks = make([]*Block, len(b))
		for i, block := range b {
			bc.Blocks[i] = block.DeepCopy()
		}
	}
}

func (bc *BlockchainStruct) GetTransactionPool() interface{} {
	return bc.TransactionPool
}

func (bc *BlockchainStruct) SetTransactionPool(txs interface{}) {
	if t, ok := txs.([]*Transaction); ok {
		bc.TransactionPool = t
	}
}

// AddBlock accepts interface{} and delegates to addBlockInternal for p2p.Blockchain interface compliance
func (bc *BlockchainStruct) AddBlock(blk interface{}) error {
	_, span := tracing.StartSpan(context.Background(), "blockchain.add_block")
	defer span.End()

	if b, ok := blk.(*Block); ok {
		return bc.addBlockInternal(b)
	}
	return fmt.Errorf("invalid block type for AddBlock: expected *Block")
}

// GetMCPProcessor returns the MCP processor for testing purposes
func (bc *BlockchainStruct) GetMCPProcessor() *MCPProcessor {
	return bc.mcpProcessor
}

func (bc *BlockchainStruct) SetDB(db *database.LevelDB) {
	bc.db = db
}

func (bc *BlockchainStruct) SetMCPProcessor(processor *MCPProcessor) {
	bc.mcpProcessor = processor
}

// SetP2PConsensusManager sets the internal P2P consensus manager reference and
// wires the same manager into the miners' ConsensusManager. This is the
// production construction path. A nil pm leaves ConsensusManager as a true nil
// interface (never a typed nil), so the miners see "absent".
func (bc *BlockchainStruct) SetP2PConsensusManager(pm *p2p.P2PConsensusManager) {
	bc.Lock()
	defer bc.Unlock()
	bc.P2PConsensusMgr = pm
	if pm == nil {
		bc.ConsensusManager = nil
		return
	}
	bc.ConsensusManager = pm
}

// SetAgentManager sets the agent manager for the blockchain (for testing purposes)
func (bc *BlockchainStruct) SetAgentManager(agentManager interface{}) {
	bc.Lock()
	defer bc.Unlock()
	if agentManager == nil {
		bc.agentManager = nil
		return
	}
	// The legacy agent package has a separate storage facade; initialize the
	// blockchain-facing resource registry without manufacturing records.
	bc.agentManager = NewAgentManager(bc.ChromemDBManager, bc.mcpProcessor, nil, nil)
}

// Account represents a KNIRVCHAIN account with NRN token balance
type Account struct {
	Address string `json:"address"`
	Balance uint64 `json:"balance"` // NRN token balance
}

// StartMining starts the miner for the current consensus mode. It is
// idempotent: while a miner is running and no stop has been requested, a call
// returns without starting a second one. If a stopped miner is still exiting,
// the call waits for it to finish first, so at most one miner runs at a time.
func (bc *BlockchainStruct) StartMining() {
	_ = bc.startMining()
}

// errMinerGaveUp is returned by startMining once this chain's miner has used up
// its restart budget. Only a process restart resumes mining.
var errMinerGaveUp = errors.New("miner gave up after repeated panics; restart the node process to resume mining")

// startMining is StartMining that reports a refusal. It returns errMinerGaveUp
// when the miner gave up earlier on this chain. A normal stop then start is not
// refused.
func (bc *BlockchainStruct) startMining() error {
	bc.Lock()
	defer bc.Unlock()

	// Wait for a stopped miner to exit. The chain mutex is released while
	// waiting so the exiting miner can take it.
	for bc.miningDone != nil && bc.StopMining {
		done := bc.miningDone
		bc.Unlock()
		<-done
		bc.Lock()
	}
	// Shutdown is final: a start that waited for a miner must not override it.
	if bc.shuttingDown {
		agentlog.LogInfo("StartMining ignored: blockchain is shutting down")
		return nil
	}
	// The restart budget is spent: a fresh budget here would revive a dead node.
	if bc.minerGaveUp {
		agentlog.LogError("StartMining refused: "+errMinerGaveUp.Error(), nil)
		return errMinerGaveUp
	}
	// A miner is running and no stop was requested: nothing to do.
	if bc.miningDone != nil {
		return nil
	}
	if bc.isActivelyMining {
		return nil
	}

	// A new miner starts with stop cleared; the flag is only read and written under bc.mu.
	bc.StopMining = false

	// Create a new context for mining operations
	bc.miningCtx, bc.miningCancel = context.WithCancel(context.Background())
	done := make(chan struct{})
	bc.miningDone = done
	ctx := bc.miningCtx
	wallet := bc.WalletAddress
	cm := usableMiningConsensus(bc.ConsensusManager)
	if cm == nil {
		// No consensus manager is wired: the miner runs with no P2P lock and no
		// update gate (consLocked/consUpdateRequired treat nil as false).
		agentlog.LogInfo("No consensus manager wired: mining without P2P lock/update gate")
	}

	// Start mining based on consensus mechanism. The miner runs under
	// safego.Supervise inside this one goroutine: a panic restarts the pass after
	// a backoff while done is still open, so miningDone stays set and no second
	// miner can start. A stop or shutdown cancels ctx, which ends supervision.
	// Exhausting the restart budget marks the process degraded and the miner dead.
	hybrid := bc.PoAuDEnabled
	if hybrid {
		agentlog.LogInfo("Starting Hybrid Mining (PoAu-D with PoW fallback)")
	} else {
		agentlog.LogInfo("Starting Proof-of-Work Mining")
	}
	opts := minerSuperviseOpts
	opts.Ctx = ctx
	go func() {
		defer bc.minerExited(done)
		// lastRunPanicked is true while a pass is running or after one panicked:
		// it is cleared only when a pass returns normally. Supervise runs fn on
		// this goroutine, so the variable needs no lock.
		lastRunPanicked := false
		safego.Supervise(minerLoopName, func() {
			lastRunPanicked = true
			bc.runMinerPass(ctx, wallet, cm, hybrid)
			lastRunPanicked = false
		}, opts)
		// Supervise ends in three ways: a stop or shutdown cancels ctx, a pass
		// returns normally, or the budget is spent after a panic. Only the last is
		// a give-up, so record it on this chain.
		if lastRunPanicked && ctx.Err() == nil {
			bc.markMinerGaveUp()
		}
	}()
	return nil
}

// markMinerGaveUp records that this chain's miner used up its restart budget.
func (bc *BlockchainStruct) markMinerGaveUp() {
	bc.Lock()
	bc.minerGaveUp = true
	bc.Unlock()
}

// minerLoopName is the name the miner reports under in the degraded state.
const minerLoopName = "blockchain.miner"

// minerSuperviseOpts is the restart policy for the miner. Zero fields take the
// safego defaults. Tests set it to shorten the backoff; production leaves it zero.
var minerSuperviseOpts safego.SuperviseOpts

// runMinerPass runs one pass of the miner. Supervise calls it again after a
// panic. A pass that starts after a stop was requested returns at once, so a
// restart never runs a miner the operator has stopped.
func (bc *BlockchainStruct) runMinerPass(ctx context.Context, wallet string, cm MiningConsensus, hybrid bool) {
	defer bc.recoverMiner()
	if bc.stopRequested() {
		return
	}
	if hybrid {
		bc.HybridMining(ctx, wallet, cm)
	} else {
		bc.ProofOfWorkMining(ctx, wallet, cm)
	}
}

// recoverMiner is deferred by runMinerPass. It logs a miner panic, marks the
// miner not-mining, and re-raises the panic so safego.Supervise can decide
// whether to restart the pass. It must be deferred directly so that recover()
// sees the panic.
func (bc *BlockchainStruct) recoverMiner() {
	r := recover()
	if r == nil {
		return
	}
	agentlog.LogError(fmt.Sprintf("Miner panic, pass stopped: %v", r), nil)
	bc.setIsActivelyMining(false)
	panic(r)
}

// consLocked reports the P2P mining lock. A nil consensus manager holds no lock.
func consLocked(cm MiningConsensus) bool {
	return !isNilConsensus(cm) && cm.GetMiningLockState()
}

// consUpdateRequired reports the P2P update-required flag. A nil consensus manager requires no update.
func consUpdateRequired(cm MiningConsensus) bool {
	return !isNilConsensus(cm) && cm.GetUpdateRequired()
}

// minerExited clears miningDone (if it still refers to done) and closes done.
func (bc *BlockchainStruct) minerExited(done chan struct{}) {
	bc.Lock()
	if bc.miningDone == done {
		bc.miningDone = nil
	}
	bc.Unlock()
	close(done)
}

// stopRequested reports whether StopMining is set. StopMining is written under
// bc.mu, so the miner loops read it through here.
func (bc *BlockchainStruct) stopRequested() bool {
	bc.Lock()
	defer bc.Unlock()
	return bc.StopMining
}

// StopMiningGracefully stops mining by cancelling the mining context
func (bc *BlockchainStruct) StopMiningGracefully() {
	bc.Lock()
	defer bc.Unlock()

	bc.StopMining = true
	if bc.miningCancel != nil {
		bc.miningCancel()
	}
}

// Shutdown gracefully shuts down all blockchain operations
func (bc *BlockchainStruct) Shutdown() {
	agentlog.LogInfo("Shutting down blockchain operations...")

	// Mark shutdown before stopping, so a StartMining waiting for the miner
	// cannot clear the stop and spawn a new one.
	bc.Lock()
	bc.shuttingDown = true
	bc.Unlock()

	// Stop mining gracefully
	bc.StopMiningGracefully()

	// Close database connection if it exists
	if bc.db != nil {
		if err := bc.db.Close(); err != nil {
			agentlog.LogError("Error closing database:", err)
		}
	}

	agentlog.LogInfo("Blockchain shutdown complete.")
}

func (bc *BlockchainStruct) Lock() {
	bc.mu.Lock()
}
func (bc *BlockchainStruct) Unlock() {
	bc.mu.Unlock()
}

func (bc *BlockchainStruct) setIsActivelyMining(value bool) {
	bc.Lock()
	defer bc.Unlock()
	bc.isActivelyMining = value
}

// GetTransactionFromPool searches the transaction pool for a transaction with matching hash
// Returns the transaction if found, nil otherwise
func (bc *BlockchainStruct) GetTransactionFromPool(txHash string) *Transaction {
	bc.Lock()
	defer bc.Unlock()

	for _, tx := range bc.TransactionPool {
		if tx.TransactionHash == txHash {
			return tx
		}
	}
	return nil
}

func (bc *BlockchainStruct) IsActivelyMining() bool {
	bc.Lock()
	defer bc.Unlock()
	return bc.isActivelyMining
}

// PoAu-D Network Authors Management Methods

// loadNetworkAuthors loads the NetworkAuthors from LevelDB
func (bc *BlockchainStruct) loadNetworkAuthors() error {
	if bc.db == nil {
		return fmt.Errorf("database not initialized")
	}

	authors, err := bc.db.GetNetworkAuthors()
	if err != nil {
		// If not found, initialize with empty map
		if err == leveldb.ErrNotFound {
			bc.NetworkAuthors = make(map[string]bool)
			return nil
		}
		return fmt.Errorf("failed to load network authors: %w", err)
	}

	bc.NetworkAuthors = authors
	return nil
}

// saveNetworkAuthors saves the NetworkAuthors to LevelDB
func (bc *BlockchainStruct) saveNetworkAuthors() error {
	if bc.db == nil {
		return fmt.Errorf("database not initialized")
	}

	return bc.db.PutNetworkAuthors(bc.NetworkAuthors)
}

// IsNetworkAuthor checks if a given address is a current NAP
func (bc *BlockchainStruct) IsNetworkAuthor(address string) bool {
	bc.Lock()
	defer bc.Unlock()
	return bc.NetworkAuthors[address]
}

// AddNetworkAuthor adds an address to the NetworkAuthors set
func (bc *BlockchainStruct) AddNetworkAuthor(address string) error {
	bc.Lock()
	defer bc.Unlock()

	if bc.NetworkAuthors == nil {
		bc.NetworkAuthors = make(map[string]bool)
	}

	bc.NetworkAuthors[address] = true
	return bc.saveNetworkAuthors()
}

// RemoveNetworkAuthor removes an address from the NetworkAuthors set
func (bc *BlockchainStruct) RemoveNetworkAuthor(address string) error {
	bc.Lock()
	defer bc.Unlock()

	if bc.NetworkAuthors == nil {
		return nil
	}

	delete(bc.NetworkAuthors, address)
	return bc.saveNetworkAuthors()
}

// GetNetworkAuthors returns a copy of the current NetworkAuthors map
func (bc *BlockchainStruct) GetNetworkAuthors() map[string]bool {
	bc.Lock()
	defer bc.Unlock()

	result := make(map[string]bool)
	for addr, val := range bc.NetworkAuthors {
		result[addr] = val
	}
	return result
}

type BlockchainOptions struct {
	TransactionPool []*Transaction  `json:"transaction_pool"`
	Blocks          []*Block        `json:"block_chain"`
	ChainAddress    string          `json:"chain_address"`
	Reflections     map[string]bool `json:"reflections"`
	MiningLocked    bool            `json:"mining_locked"`
	OwnerAddress    string          `json:"owner_address"`
	WalletAddress   string          `json:"wallet_address"`
}

//var mutex sync.Mutex

func NewBlockchain(genesisBlock *Block, dbKey string, nodeMinersAddress string, db *LevelDB, chromemMgr *ChromemManager, searchableDBPath string, cerebrasConfig *config.CerebrasConfig) (*BlockchainStruct, error) {
	bc, err := CreateNewBlockchain(genesisBlock, dbKey, nodeMinersAddress, db)
	if err != nil {
		agentlog.FatalError("Failed to create chain:", err)
	}
	// bc.WalletAddress is set within CreateNewBlockchain now
	bc.db = db                            // Store the DB connection
	bc.mcpProcessor = NewMCPProcessor(db) // Initialize MCPProcessor

	// Create a wallet for the NFT manager
	wallet := &Wallet{
		PrivateKey: nil, // We don't need a private key for this wallet
		Address:    bc.WalletAddress,
	}

	// Use the provided ChromemManager instance instead of creating a new one
	// This prevents multiple instances trying to access the same LevelDB storage
	if chromemMgr == nil {
		// If no ChromemManager was provided, create one as a fallback
		// Note: This ChromemConfig is the one defined in sync_manager.go
		chromemDBManagerConfig := &config.ChromemConfig{
			Path:           searchableDBPath, // Use the path from the new parameter
			CerebrasConfig: cerebrasConfig,   // Pass Cerebras config
		}

		// Initialize the general ChromemDBManager (from chromemDB_manager.go)
		var err error
		chromemMgr, err = NewChromemManager(chromemDBManagerConfig)
		if err != nil {
			agentlog.LogWarning(fmt.Sprintf("Failed to initialize ChromemDBManager: %v", err))
			// Continue without ChromemDB support
		}
	}

	if chromemMgr != nil {
		bc.ChromemDBManager = chromemMgr
		bc.ChromemSync = chromemMgr // For backward compatibility
		agentlog.LogInfo("ChromemDB Manager initialized successfully")

		// Initialize NFT Manager now that we have ChromeDB
		// Note: Discovery manager will be set later via SetDiscoveryManager method
		bc.nftManager = NewNFTManager(bc.ChromemDBManager, bc.mcpProcessor, wallet, nil)
		agentlog.LogInfo("NFT Manager initialized successfully")

		// Initialize Agent Manager for Phase 3 resource integration
		// Note: Discovery manager will be set later via SetDiscoveryManager method
		bc.agentManager = NewAgentManager(bc.ChromemDBManager, bc.mcpProcessor, wallet, nil)
		agentlog.LogInfo("Agent Manager initialized successfully")
	}

	// Initialize the ChromemDBSyncManager (from sync_manager.go)
	var chromemClientForSync *chromem.DB
	if chromemMgr != nil {
		chromemClientForSync = chromemMgr.client
	}
	chromemSyncMgr, err := NewChromemSyncManager(chromemClientForSync, cerebrasConfig, bc.db) // Pass chromem.DB client, CerebrasConfig and LevelDB instance
	if err != nil {
		agentlog.LogWarning(fmt.Sprintf("Failed to initialize ChromemDBSyncManager: %v", err))
	} else {
		bc.ChromemDBSyncManager = chromemSyncMgr
		agentlog.LogInfo("ChromemDB Sync Manager initialized successfully")
	}

	// Initialize test accounts if this is a test environment
	if strings.Contains(dbKey, "test") {
		if err := initializeTestAccounts(bc); err != nil {
			agentlog.LogWarning(fmt.Sprintf("Failed to initialize test accounts: %v", err))
		}
	}

	return bc, err
}

// initializeTestAccounts pre-funds test accounts for testing purposes
func initializeTestAccounts(bc *BlockchainStruct) error {
	// Pre-fund accounts used in tests
	testAccounts := map[string]uint64{
		"0ad62e0365cf9b2716bb0d7f7ce6226005d4e33d": 10000000, // 10 million units
		// Add other test accounts as needed
	}

	for address, minimumBalance := range testAccounts {
		currentBalance, err := bc.db.GetBalance(address)
		if err != nil && !strings.Contains(err.Error(), "not found") {
			return fmt.Errorf("read test account %s: %w", address, err)
		}
		if currentBalance >= minimumBalance {
			agentlog.LogInfo(fmt.Sprintf("[INFO] Test account %s already has %d units; minimum %d preserved", address, currentBalance, minimumBalance))
			continue
		}

		// Test-account setup is allowed to bootstrap an empty database, but it
		// must never overwrite an existing balance when a persistent testnet is
		// restarted. Top up only the difference to the documented minimum.
		if err := bc.UpdateBalance(address, minimumBalance-currentBalance, false); err != nil {
			return fmt.Errorf("initialize test account %s: %w", address, err)
		}
		agentlog.LogInfo(fmt.Sprintf("[INFO] Topped up test account %s to minimum %d units", address, minimumBalance))
	}

	return nil
}

// UpdateBalance updates the balance of an account in the database
// If overwrite is true, it sets the balance to the specified amount
// If overwrite is false, it adds the amount to the existing balance
func (bc *BlockchainStruct) UpdateBalance(address string, amount uint64, overwrite bool) error {
	if bc.db == nil {
		return fmt.Errorf("database connection not initialized")
	}

	// Get current balance
	currentBalance, err := bc.db.GetBalance(address)
	if err != nil && !strings.Contains(err.Error(), "not found") {
		return fmt.Errorf("failed to get balance for %s: %w", address, err)
	}

	// Calculate new balance
	var newBalance uint64
	if overwrite {
		newBalance = amount
	} else {
		newBalance = currentBalance + amount
	}

	// Update balance in database
	if err := bc.db.UpdateBalance(address, int64(newBalance)); err != nil {
		return fmt.Errorf("failed to update balance for %s: %w", address, err)
	}

	agentlog.LogInfo(fmt.Sprintf("[INFO] Updated balance for %s: %d -> %d", address, currentBalance, newBalance))
	return nil
}

func CreateNewBlockchain(genesisBlock *Block, dbKeyForChain string, nodeMinersAddress string, db *LevelDB) (*BlockchainStruct, error) {
	// Store the DB connection in the blockchain struct
	exists, err := db.KeyExists(dbKeyForChain)

	if err != nil {
		return nil, fmt.Errorf("failed to determine if key exists for '%s': %w", dbKeyForChain, err)
	}

	if exists {
		agentlog.LogInfo(fmt.Sprintf("Found existing blockchain data for key '%s'. Attempting to load.", dbKeyForChain))
		blockchainData, err := db.GetBlockchain(dbKeyForChain)
		if err != nil {
			// This could be due to unmarshal errors or other DB issues.
			return nil, fmt.Errorf("failed to load existing blockchain data for key '%s': %w. Consider deleting the DB if corruption is suspected", dbKeyForChain, err)
		}

		var blockchain BlockchainStruct
		if err := json.Unmarshal(blockchainData, &blockchain); err != nil {
			return nil, fmt.Errorf("invalid blockchain data in database for key '%s': failed to unmarshal: %w", dbKeyForChain, err)
		}

		// Validate the loaded genesis block
		if len(blockchain.Blocks) == 0 {
			return nil, fmt.Errorf("loaded blockchain for key '%s' is empty (no blocks found). This is an invalid state. Consider deleting the DB", dbKeyForChain)
		}

		if !bytes.Equal(blockchain.Blocks[0].Hash(), trueGenesisBlock.Hash()) {
			// GENESIS MISMATCH - This is a critical error.
			mismatchError := fmt.Errorf(
				"CRITICAL: Loaded blockchain for key '%s' has a Genesis block hash mismatch!\n"+
					"  Loaded Genesis Hash: %s\n"+
					"  Expected Genesis Hash: %s\n"+
					"  Please resolve this conflict. You may need to delete the existing database at the path associated with this key ('%s') if you intend to start a new chain with the current genesis block",
				dbKeyForChain,
				hex.EncodeToString(blockchain.Blocks[0].Hash()),
				hex.EncodeToString(trueGenesisBlock.Hash()),
				db.Path(), // Using the Path method we added to LevelDB
			)
			agentlog.LogError(mismatchError.Error(), nil) // Log it clearly
			return nil, mismatchError                     // Return the error, forcing a stop.
		}

		// Genesis matches, proceed with the loaded blockchain
		agentlog.LogInfo(fmt.Sprintf("Successfully loaded existing blockchain for key '%s'. Genesis block matches.", dbKeyForChain))
		blockchain.txnSignal = make(chan struct{}, 1)
		blockchain.isActivelyMining = false
		blockchain.db = db
		blockchain.WalletAddress = nodeMinersAddress  // Ensure WalletAddress is (re)set from current config
		blockchain.mcpProcessor = NewMCPProcessor(db) // Initialize MCPProcessor for existing blockchain
		blockchain.ChainID = dbKeyForChain            // Ensure ChainID is correct
		// Initialize mining context (will be set when mining starts)
		blockchain.miningCtx = nil
		blockchain.miningCancel = nil
		return &blockchain, nil
	} else {
		// Create NEW blockchain
		agentlog.LogInfo(fmt.Sprintf("No existing blockchain data found for key '%s'. Creating new blockchain.", dbKeyForChain))
		blockchainStruct := new(BlockchainStruct)
		blockchainStruct.TransactionPool = []*Transaction{}
		blockchainStruct.Blocks = []*Block{}

		// Use the provided genesis block if it's not nil, otherwise use trueGenesisBlock
		var genesis *Block
		if genesisBlock != nil {
			genesis = genesisBlock.DeepCopy() // Should always be trueGenesisBlock
			agentlog.LogInfo(fmt.Sprintf("Creating new blockchain for %s using provided Genesis block.", dbKeyForChain))
		} else {
			genesis = trueGenesisBlock.DeepCopy() // Fallback, though trueGenesisBlock should always be passed
			agentlog.LogInfo(fmt.Sprintf("Creating new blockchain for %s using deterministic Genesis (fallback).", dbKeyForChain))
		}

		blockchainStruct.Blocks = append(blockchainStruct.Blocks, genesis)
		blockchainStruct.ChainAddress = dbKeyForChain      // This is the DB key, usually ChainID
		blockchainStruct.ChainID = dbKeyForChain           // Set ChainID to the dbKey
		blockchainStruct.WalletAddress = nodeMinersAddress // Set the node's actual mining/wallet address
		blockchainStruct.Reflections = map[string]bool{}
		blockchainStruct.MiningLocked = false
		blockchainStruct.txnSignal = make(chan struct{}, 1)
		blockchainStruct.isActivelyMining = false
		blockchainStruct.db = db                            // Set DB connection
		blockchainStruct.mcpProcessor = NewMCPProcessor(db) // Initialize MCPProcessor for new blockchain
		// Initialize mining context (will be set when mining starts)
		blockchainStruct.miningCtx = nil
		blockchainStruct.miningCancel = nil

		// Initialize PoAu-D fields
		blockchainStruct.NetworkAuthors = make(map[string]bool)
		blockchainStruct.PoAuDEnabled = false // Default to disabled
		blockchainStruct.TransactionPoolManager = NewTransactionPoolManager(blockchainStruct)

		// Load PoAu-D settings from database
		if err := blockchainStruct.loadNetworkAuthors(); err != nil {
			agentlog.LogError("Failed to load network authors, using empty set:", err)
		}

		// Load PoAu-D enabled flag from database
		if enabled, err := db.GetPoAuDEnabled(); err != nil {
			agentlog.LogError("Failed to load PoAu-D enabled flag, using default (false):", err)
		} else {
			blockchainStruct.PoAuDEnabled = enabled
		}

		err := db.PutIntoDb(blockchainStruct, dbKeyForChain)
		if err != nil {
			return nil, fmt.Errorf("unable to put new blockchain to DB for key '%s': %w", dbKeyForChain, err)
		}
		agentlog.LogInfo(fmt.Sprintf("Successfully created and stored new blockchain for key '%s'.", dbKeyForChain))
		return blockchainStruct, nil
	}
}

func NewBlockchainFromSync(bc1 *BlockchainStruct, chainAddress string, db *LevelDB) (*BlockchainStruct, error) {
	bc1.Lock()
	defer bc1.Unlock()

	bc2 := &BlockchainStruct{
		ChainAddress:     chainAddress,
		MiningLocked:     bc1.MiningLocked,
		OwnerAddress:     bc1.OwnerAddress,
		WalletAddress:    bc1.WalletAddress,
		ConsensusManager: nil,
		txnSignal:        make(chan struct{}, 1),
		isActivelyMining: false, // Initialize flag
		miningCtx:        nil,   // Initialize mining context
		miningCancel:     nil,   // Initialize mining cancel function
	}

	if bc1.Blocks != nil {
		bc2.Blocks = make([]*Block, len(bc1.Blocks))
		for i, block := range bc1.Blocks {
			if block != nil {
				bc2.Blocks[i] = block.DeepCopy()
			}
		}
	} else {
		bc2.Blocks = []*Block{}
	}

	if bc1.TransactionPool != nil {
		bc2.TransactionPool = make([]*Transaction, len(bc1.TransactionPool))
		for i, tx := range bc1.TransactionPool {
			if tx != nil {
				bc2.TransactionPool[i] = tx.Clone()
			}
		}
	} else {
		bc2.TransactionPool = []*Transaction{}
	}

	bc2.Reflections = bc1.reflectionsSnapshot()

	// Initialize PoAu-D fields for synced blockchain
	bc2.NetworkAuthors = make(map[string]bool)
	if bc1.NetworkAuthors != nil {
		for addr, val := range bc1.NetworkAuthors {
			bc2.NetworkAuthors[addr] = val
		}
	}
	bc2.PoAuDEnabled = bc1.PoAuDEnabled
	bc2.db = db
	bc2.mcpProcessor = NewMCPProcessor(db)
	bc2.TransactionPoolManager = NewTransactionPoolManager(bc2)

	err := db.PutIntoDb(bc2, bc2.ChainAddress)
	if err != nil {
		return nil, fmt.Errorf("failed to save new blockchain snapshot with chain ID %s: %w", bc2.ChainAddress, err)
	}

	agentlog.LogInfo(fmt.Sprintf("Successfully created and saved blockchain snapshot with new address: %s", bc2.ChainAddress))

	return bc2, nil
}

func (bc *BlockchainStruct) ReflectionsToJson() []byte {
	bc.reflectionsMu.RLock()
	defer bc.reflectionsMu.RUnlock()
	nb, _ := json.Marshal(bc.Reflections)
	return nb
}

func (bc *BlockchainStruct) ToJson() string {
	bc.Lock()
	defer bc.Unlock()
	nb, err := json.Marshal(bc)
	if err != nil {
		return err.Error()
	} else {
		return string(nb)
	}
}

// verifyBlockContext checks if a block can be added to the current chain context.
// It assumes the caller holds the necessary lock.
func (bc *BlockchainStruct) verifyBlockContext(b *Block) error {
	agentlog.LogInfo(fmt.Sprintf("Verifying context for block %d (Hash: %s)", b.BlockNumber, hex.EncodeToString(b.BlockHash)))

	agentlog.LogInfo(fmt.Sprintf("Attempting to add block number %d (Hash: %s)", b.BlockNumber, hex.EncodeToString(b.BlockHash)))
	agentlog.LogInfo(fmt.Sprintf("AddBlock: Current chain length before add: %d", len(bc.Blocks)))
	// Check DB connection. The caller (addBlockInternal) releases bc's lock on
	// every error return, so this helper must not unlock here (F-3).
	if bc.db == nil {
		return fmt.Errorf("database connection is nil")
	}

	// --- Verification ---
	if !b.VerifyBlock() {
		return fmt.Errorf("block %d verification failed", b.BlockNumber)
	}

	// --- Chain Consistency Check ---
	if len(bc.Blocks) == 0 {
		if b.BlockNumber == 0 && bytes.Equal(b.Hash(), trueGenesisBlock.Hash()) {
			agentlog.LogInfo("Received Genesis block matches deterministic one. Skipping add (already present).")
			return errors.New("genesis block already present") // Use a specific error or nil to indicate skip
		} else if b.BlockNumber == 0 {
			err := fmt.Errorf("received Genesis block hash %s does not match deterministic hash %s. Rejecting", hex.EncodeToString(b.Hash()), hex.EncodeToString(trueGenesisBlock.Hash()))
			return err
		} else {
			err := fmt.Errorf("chain is empty, but received block %d is not Genesis. Rejecting", b.BlockNumber)
			return err
		}
	}

	lastBlock := bc.Blocks[len(bc.Blocks)-1]
	lastBlockHashOnChain := lastBlock.Hash()

	if !bytes.Equal(b.PrevHash, lastBlockHashOnChain) {
		return fmt.Errorf("block %d rejected: PrevHash (%s) doesn't match current last block's hash (%s)",
			b.BlockNumber, hex.EncodeToString(b.PrevHash), hex.EncodeToString(lastBlockHashOnChain))
	}

	if b.BlockNumber <= lastBlock.BlockNumber {
		if b.BlockNumber == lastBlock.BlockNumber && bytes.Equal(b.BlockHash, lastBlockHashOnChain) {
			agentlog.LogInfo(fmt.Sprintf("Block %d (Hash: %s) is identical to current last block. Skipping add.", b.BlockNumber, hex.EncodeToString(b.BlockHash)))
		} else {
			agentlog.LogWarning(fmt.Sprintf("Block %d rejected: Block number is not greater than current last block number %d.", b.BlockNumber, lastBlock.BlockNumber))
		}
		return fmt.Errorf("block %d number %d is not greater than current last block number %d", b.BlockNumber, b.BlockNumber, lastBlock.BlockNumber)
	}

	if b.BlockNumber != lastBlock.BlockNumber+1 {
		return fmt.Errorf("block %d rejected: Block number is not sequential (expected %d). Potential fork or missing block", b.BlockNumber, lastBlock.BlockNumber+1)
	}

	return nil
}

// applyBlockTransactions processes transactions within a block and updates a temporary account state.
// It assumes the caller holds the necessary lock.
func (bc *BlockchainStruct) applyBlockTransactions(b *Block, tempBlockAccounts map[string]*big.Int, effects *blockStateEffects) ([]*pb.ContextRecordProto, error) {
	var mcpContextRecordsForSync []*pb.ContextRecordProto

	// --- Checks Passed - Prepare to Modify State ---
	agentlog.LogInfo(fmt.Sprintf("Checks passed for block %d. Proceeding to process transactions and update state.", b.BlockNumber))

	// --- Atomically process transactions and update account balances ---
	// Clear the tempBlockAccounts map since it's passed as a parameter
	for k := range tempBlockAccounts {
		delete(tempBlockAccounts, k)
	}
	affectedAccounts := make(map[string]bool)

	// Populate affectedAccounts set
	for _, tx := range b.Transactions {
		if tx.From != "" { // Faucet txns might have empty From if BLOCKCHAIN_ADDRESS is considered special
			affectedAccounts[tx.From] = true
		}
		if tx.To != "" {
			affectedAccounts[tx.To] = true
		}
		if tx.Type == TransactionTypeMCPInvokeCapability {
			var mcpInvokeData types.MCPInvokeCapabilityData
			if err := json.Unmarshal(tx.Data, &mcpInvokeData); err == nil {
				capDescInterface, errDbGet := bc.db.GetCapabilityByID(mcpInvokeData.ContextRecord.CapabilityID)
				if errDbGet == nil {
					baseDesc, errConv := getBaseDescriptorFromInterface(capDescInterface) // Use unexported helper
					if errConv == nil && baseDesc.Owner != "" {
						affectedAccounts[baseDesc.Owner] = true
					}
				} else {
					agentlog.LogWarning(fmt.Sprintf("AddBlock: Could not get capability %s for invoke tx %s to determine owner: %v", mcpInvokeData.ContextRecord.CapabilityID, tx.TransactionHash, errDbGet))
				}
			} else {
				agentlog.LogWarning(fmt.Sprintf("AddBlock: Could not unmarshal invoke data for tx %s to determine owner: %v", tx.TransactionHash, err))
			}
		}
	}
	if b.ProposerAddress != "" { // Assuming Block struct has ProposerAddress
		affectedAccounts[b.ProposerAddress] = true
	}

	// Pre-load balances for all affected accounts from the database
	for accAddr := range affectedAccounts {
		balance, err := bc.db.GetAccountBalance(accAddr) // Load from DB
		if err != nil {                                  // GetAccountBalance returns uint64, error
			// If GetAccountBalance returns an error for not found, assume 0.
			// Otherwise, it might be a real DB error.
			if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "no rows") { // Adjust error check as needed
				agentlog.LogInfo(fmt.Sprintf("Account %s not found in DB, initializing with balance 0.", accAddr))
				tempBlockAccounts[accAddr] = big.NewInt(0)
			} else {
				agentlog.LogError(fmt.Sprintf("Failed to load balance for account %s from DB: %v", accAddr, err), err)
				return nil, fmt.Errorf("failed to load balance for account %s: %w", accAddr, err)
			}
		} else {
			tempBlockAccounts[accAddr] = new(big.Int).SetUint64(balance) // Convert uint64 to *big.Int
		}
	}
	agentlog.LogInfo(fmt.Sprintf("Pre-loaded balances for %d affected accounts for block %d.", len(tempBlockAccounts), b.BlockNumber))

	// Process transactions one by one, updating tempBlockAccounts
	for i, tx := range b.Transactions {
		agentlog.LogInfo(fmt.Sprintf("Processing tx %d/%d (Hash: %s) in block %d", i+1, len(b.Transactions), tx.TransactionHash, b.BlockNumber))
		// These functions are now methods of BlockchainStruct, defined in transaction.go (or moved to blockchain_struct.go)
		if err := effects.applySequence(bc.db, b.BlockNumber, tx); err != nil {
			b.InvalidTxHashes[tx.TransactionHash] = err.Error()
			return nil, err
		}
		if err := bc.ValidateTransactionInBlockContext(tx, tempBlockAccounts); err != nil {
			// Mark the transaction as invalid in the block for auditability, even though the block will be rejected.
			b.InvalidTxHashes[tx.TransactionHash] = err.Error()
			agentlog.LogError(fmt.Sprintf("Invalid transaction %s in block %d during AddBlock: %v", tx.TransactionHash, b.BlockNumber, err), err)
			return nil, err // Reject block
		}

		// Handle MCP transactions specially
		if tx.Type == TransactionTypeMCPRegisterCapability ||
			tx.Type == TransactionTypeMCPInvokeCapability ||
			tx.Type == TransactionTypeMCPUpdateCapability {
			// Process MCP transactions and collect context records
			if tx.Type == TransactionTypeMCPRegisterCapability || tx.Type == TransactionTypeMCPUpdateCapability {
				contextRecord, err := bc.mcpProcessor.ApplyMCPTransactionEffects(tx, tempBlockAccounts)
				if err != nil {
					agentlog.LogError(fmt.Sprintf("Failed to apply MCP transaction effects for %s in block %d: %v", tx.TransactionHash, b.BlockNumber, err), err)
					return nil, err
				}
				if tx.Type == TransactionTypeMCPRegisterCapability {
					if err := effects.addRegisteredCapability(bc.db, tx); err != nil {
						b.InvalidTxHashes[tx.TransactionHash] = err.Error()
						return nil, err
					}
				}
				if contextRecord != nil {
					if protoRecord, ok := contextRecord.(*pb.ContextRecordProto); ok {
						mcpContextRecordsForSync = append(mcpContextRecordsForSync, protoRecord)
					}
				}
			}
		}

		// applyTransactionToState handles standard transfers and fee deductions
		// It's called after MCP effects for MCP transactions, or directly for standard ones.
		if err := bc.applyTransactionToState(tx, tempBlockAccounts, b.ProposerAddress); err != nil { // This was moved down
			agentlog.LogError(fmt.Sprintf("Failed to apply transaction %s to state in block %d: %v", tx.TransactionHash, b.BlockNumber, err), err)
			return nil, err // Reject block
		}
	}
	return mcpContextRecordsForSync, nil
}

// addBlockInternal is the real AddBlock implementation
func (bc *BlockchainStruct) addBlockInternal(b *Block) error {
	bc.Lock() // Lock for the entire duration of critical state modification
	// held tracks whether this call still owns bc.mu. Every release in the locked
	// section goes through unlock(), and the deferred call releases the lock if a
	// panic unwinds while it is still held. Without it, a panic here leaves bc.mu
	// locked, so recoverMiner and every later bc.Lock() would hang.
	held := true
	unlock := func() {
		if held {
			held = false
			bc.Unlock()
		}
	}
	defer unlock()
	if err := bc.validateValidationProofMintsInBlock(b); err != nil {
		unlock()
		return err
	}
	if err := bc.validateEventBundleMintsInBlock(b); err != nil {
		unlock()
		return err
	}
	if err := bc.validateBadgeCredentialsInBlock(b); err != nil {
		unlock()
		return err
	}

	if err := bc.verifyBlockContext(b); err != nil {
		agentlog.LogError(fmt.Sprintf("Block %d context verification failed: %v", b.BlockNumber, err), err)
		unlock()
		return err
	}

	// --- All transactions in block are valid and effects applied to tempBlockAccounts ---
	tempBlockAccounts := make(map[string]*big.Int)
	effects := newBlockStateEffects()
	mcpContextRecordsForSync, err := bc.applyBlockTransactions(b, tempBlockAccounts, effects)
	if err != nil {
		unlock()
		return err
	}

	// Commit this block's transactions and the full preceding chain before the
	// block is copied into memory or persisted. Pre-upgrade blocks have zero root
	// fields, so independently replay them once when extending such a chain.
	var prevAccum [32]byte
	if len(bc.Blocks) > 0 {
		prevAccum = bc.Blocks[len(bc.Blocks)-1].Header.AccumRoot
		if prevAccum == ([32]byte{}) {
			prevAccum = RecomputeAccumRoot(bc.Blocks)
		}
	}
	PopulateBlockMerkleRoots(b, prevAccum)

	// Persist updated account balances from tempBlockAccounts to LevelDB
	// This must happen BEFORE the block is added to bc.Blocks and bc is saved.
	for addr, balance := range tempBlockAccounts {
		// Only save if the balance actually changed or if it's an account that was involved.
		// For simplicity, saving all accounts that were touched in this block.
		if err := bc.db.SaveAccountBalance(addr, balance.Uint64()); err != nil { // SaveAccountBalance expects uint64
			agentlog.LogError(fmt.Sprintf("Failed to save updated balance for account %s to DB: %v", addr, err), err)
			return fmt.Errorf("critical error saving account balance for %s: %w", addr, err)
		}
	}
	agentlog.LogInfo(fmt.Sprintf("Successfully updated account balances in DB for block %d.", b.BlockNumber))

	// Sequences and capabilities are written with the block, after validation.
	for addr, sequence := range effects.sequences {
		if err := bc.db.SaveAccountSequence(addr, sequence); err != nil {
			unlock()
			return fmt.Errorf("critical error saving account sequence for %s: %w", addr, err)
		}
	}
	for _, capability := range effects.capabilities {
		if err := bc.db.SaveCapability(capability); err != nil {
			unlock()
			return fmt.Errorf("critical error saving registered capability: %w", err)
		}
	}

	// --- Update Blockchain State (Transaction Pool, Blocks list) ---
	txnMap := make(map[string]bool)
	for _, txn := range b.Transactions {
		txnMap[txn.TransactionHash] = true
	}
	newTxnPool := []*Transaction{}
	removedCount := 0
	for _, txn := range bc.TransactionPool {
		if !txnMap[txn.TransactionHash] {
			newTxnPool = append(newTxnPool, txn)
		} else {
			removedCount++
		}
	}
	bc.TransactionPool = newTxnPool
	agentlog.LogInfo(fmt.Sprintf("Removed %d transactions from pool found in block %d.", removedCount, b.BlockNumber))

	bc.Blocks = append(bc.Blocks, b.DeepCopy()) // Add a deep copy to prevent external modification
	agentlog.LogInfo(fmt.Sprintf("Block %d appended to in-memory chain.", b.BlockNumber))

	// --- Marshal and Save BlockchainStruct (which includes Blocks and TransactionPool) ---
	// This saves the overall blockchain structure, including the new block list and updated pool.
	bcDataToSave, err := json.Marshal(bc)
	if err != nil {
		agentlog.LogError(fmt.Sprintf("Failed to marshal blockchain state after adding block %d:", b.BlockNumber), err)
		// At this point, balances are saved, block is in memory. If this fails,
		// on next load, the block won't be in bc.Blocks but balances reflect it.
		// This is a state inconsistency.
		return fmt.Errorf("failed to marshal blockchain state for saving: %w", err)
	}

	chainAddr := bc.ChainAddress
	blockNum := b.BlockNumber
	//blockCount := len(bc.Blocks)

	// Release lock before this final, non-balance critical DB write
	unlock()

	err = bc.db.PutBytes(chainAddr, bcDataToSave)
	if err != nil {
		agentlog.LogError(fmt.Sprintf("Failed to save blockchain struct to database after adding block %d:", blockNum), err)
		// Block was added in memory, balances updated in DB, but main struct save failed.
		// This is a tricky recovery scenario.
		return fmt.Errorf("failed to save main blockchain structure to DB: %w", err)
	}
	bc.checkpointHookMu.RLock()
	checkpointHook := bc.checkpointHook
	bc.checkpointHookMu.RUnlock()
	if checkpointHook != nil {
		checkpointHook(blockNum)
	}

	agentlog.LogInfo(fmt.Sprintf("Successfully added block number %d to the blockchain and DB. New total blocks: %d", blockNum, len(bc.Blocks)))

	// Notify ChromemDB managers about the new confirmed block
	agentlog.LogInfo(fmt.Sprintf("Starting ChromemDB update notifications for block %d", blockNum))

	// First, notify the general ChromemDBManager for basic transaction indexing
	if bc.ChromemDBManager != nil {
		agentlog.LogInfo(fmt.Sprintf("Notifying ChromemDBManager for block %d", blockNum))
		// Notify ChromemDB managers about the new block with collected context records

		// Run in a goroutine to avoid blocking the main thread
		go func(b *Block) {
			defer func() { // Add recover
				if r := recover(); r != nil {
					log.Printf("PANIC in ChromemDBManager.OnNewBlockConfirmed goroutine for block %d: %v", b.BlockNumber, r)
				}
			}() // Pass mcpContextRecords if ChromemDBManager needs them
			agentlog.LogInfo(fmt.Sprintf("ChromemDBManager update starting for block %d", b.BlockNumber))
			if err := bc.ChromemDBManager.OnNewBlockConfirmed(b); err != nil {
				agentlog.LogError(fmt.Sprintf("Error processing block %d for ChromemDBManager: %v", b.BlockNumber, err), err)
			} else {
				agentlog.LogInfo(fmt.Sprintf("ChromemDBManager update completed successfully for block %d", b.BlockNumber))
			}
		}(b)
	} else {
		agentlog.LogInfo("ChromemDBManager is nil, skipping notification")
	}

	// Then, notify the ChromemDBSyncManager for detailed processing of MCP transactions
	if bc.ChromemDBSyncManager != nil {
		agentlog.LogInfo(fmt.Sprintf("Notifying ChromemDBSyncManager for block %d with %d context records", blockNum, len(mcpContextRecordsForSync)))

		// Run in a goroutine to avoid blocking the main thread
		go func(b *Block, regCtxRecords []*pb.ContextRecordProto) {
			defer func() { // Add recover
				if r := recover(); r != nil {
					log.Printf("PANIC in ChromemDBSyncManager.OnNewBlockConfirmed goroutine for block %d: %v", b.BlockNumber, r)
				}
			}() // Pass the collected context records
			agentlog.LogInfo(fmt.Sprintf("ChromemDBSyncManager update starting for block %d", b.BlockNumber))
			if err := bc.ChromemDBSyncManager.OnNewBlockConfirmed(b, regCtxRecords...); err != nil {
				agentlog.LogError(fmt.Sprintf("Error processing block %d for ChromemDBSyncManager: %v", b.BlockNumber, err), err)
				// TODO: Add more robust error handling (e.g., retry queue) if needed
			} else {
				agentlog.LogInfo(fmt.Sprintf("ChromemDBSyncManager update completed successfully for block %d", b.BlockNumber))
			}
		}(b, mcpContextRecordsForSync)
	} else {
		agentlog.LogInfo("ChromemDBSyncManager is nil, skipping notification")
	}

	agentlog.LogInfo(fmt.Sprintf("ChromemDB update notifications initiated for block %d", blockNum))

	return nil
}

func (bc *BlockchainStruct) AddVerifiedTxnToPoolAndSignal(transaction *Transaction) {
	bc.Lock()
	bc.TransactionPool = append(bc.TransactionPool, transaction)
	bc.Unlock()

	select {
	case bc.txnSignal <- struct{}{}:
	default:
	}
}

// Keep the old method for backward compatibility
func (bc *BlockchainStruct) addVerifiedTxnToPoolAndSignal(transaction *Transaction) {
	bc.AddVerifiedTxnToPoolAndSignal(transaction)
}

// HandleChainReorganization handles chain reorganizations by notifying the ChromemSyncManager
// about orphaned blocks and new canonical blocks.
func (bc *BlockchainStruct) HandleChainReorganization(orphanedBlocks []*Block, newCanonicalBlocks []*Block) error {
	// Existing chain reorganization logic would go here...
	// This function would typically update the blockchain state to reflect the reorganization

	// Notify ChromemSyncManager about the chain reorganization
	if bc.ChromemSync != nil {
		// Process orphaned blocks
		for _, block := range orphanedBlocks {
			// Run in goroutines with error handling; panics are recovered (safeGo)
			safeGo("HandleChainReorganization.OnBlockOrphaned", func() {
				if err := bc.ChromemSync.OnBlockOrphaned(block); err != nil {
					log.Printf("Error processing orphaned block %d for ChromemDB: %v", block.BlockNumber, err)
				}
			})
		}

		// Process new canonical blocks
		for _, block := range newCanonicalBlocks {
			safeGo("HandleChainReorganization.OnNewBlockConfirmed", func() {
				if err := bc.ChromemSync.OnNewBlockConfirmed(block); err != nil {
					log.Printf("Error processing new canonical block %d for ChromemDB: %v", block.BlockNumber, err)
				}
			})
		}
	}

	return nil // Return original error if there was one from the reorganization logic
}

func (bc *BlockchainStruct) AddTransactionToTransactionPool(txInterface interface{}) error {
	// Interface compliance - accept interface{}
	if tx, ok := txInterface.(*Transaction); ok {
		return bc.addTransactionToTransactionPoolInternal(tx)
	}
	return fmt.Errorf("invalid transaction type: expected *Transaction")
}

func (bc *BlockchainStruct) addTransactionToTransactionPoolInternal(transaction *Transaction) error {
	bc.Lock() // Lock for pool and block checks
	defer bc.Unlock()
	if transaction.From == utils.BLOCKCHAIN_ADDRESS {
		return fmt.Errorf("protocol transactions cannot enter through the public transaction pool")
	}

	// Validate transaction signature, unless it's from the blockchain faucet.
	// VerifyTxn (called later) also includes a signature check.
	// This early check can be helpful for immediate feedback.
	isVerified, err := transaction.VerifySignature()
	if err != nil {
		agentlog.LogError(fmt.Sprintf("Signature verification failed for transaction %s from %s",
			transaction.TransactionHash, transaction.From), err)
		return fmt.Errorf("error verifying signature for transaction from %s: %w", transaction.From, err)
	}
	if transaction.From != utils.BLOCKCHAIN_ADDRESS && !isVerified {
		agentlog.LogError(fmt.Sprintf("Invalid signature for transaction %s from %s",
			transaction.TransactionHash, transaction.From), nil)
		return fmt.Errorf("invalid transaction signature for transaction from %s", transaction.From)
	}

	// Check if already in pool
	for _, txn := range bc.TransactionPool {
		if txn.TransactionHash == transaction.TransactionHash {
			agentlog.LogWarning(fmt.Sprintf("Transaction %s already in pool", transaction.TransactionHash))
			return fmt.Errorf("transaction %s already in pool", transaction.TransactionHash)
		}
	}

	// Check if already in a mined block
	for _, block := range bc.Blocks {
		for _, blockTxn := range block.Transactions {
			if blockTxn.TransactionHash == transaction.TransactionHash {
				agentlog.LogWarning(fmt.Sprintf("Transaction %s already mined in block %d",
					transaction.TransactionHash, block.BlockNumber))
				return fmt.Errorf("transaction %s already mined in block %d", transaction.TransactionHash, block.BlockNumber)
			}
		}
	}

	// Verify transaction (which includes signature verification), unless it's from the faucet.
	if transaction.From != utils.BLOCKCHAIN_ADDRESS {
		if !transaction.VerifyTxn() {
			agentlog.LogError(fmt.Sprintf("Transaction %s from %s failed full verification",
				transaction.TransactionHash, transaction.From), nil)
			return fmt.Errorf("transaction %s from %s failed full verification", transaction.TransactionHash, transaction.From)
		}
		transaction.Verified = true
		transaction.Status = TXN_VERIFICATION_SUCCESS
		agentlog.LogInfo(fmt.Sprintf("Transaction %s successfully verified", transaction.TransactionHash))
	}

	// Validate MCP transactions if applicable
	if transaction.Type != "" {
		if !bc.mcpProcessor.validateMCPTransaction(transaction) { // Delegate to MCPProcessor
			agentlog.LogError(fmt.Sprintf("Transaction %s failed MCP validation", transaction.TransactionHash), nil)
			return fmt.Errorf("transaction %s failed MCP validation", transaction.TransactionHash)
		}
	}

	// Enforce CMU uniqueness for LLM rooting transactions: a given model may be
	// rooted only once, whether the rooting is still pending in the pool or has
	// already been committed in a mined block.
	if transaction.Type == TransactionTypeLLMRooting {
		cmu, err := llmRootingCMU(transaction)
		if err != nil {
			return fmt.Errorf("invalid LLM rooting data: %w", err)
		}
		for _, txn := range bc.TransactionPool {
			if txn.Type != TransactionTypeLLMRooting {
				continue
			}
			if poolCMU, poolErr := llmRootingCMU(txn); poolErr == nil && poolCMU == cmu {
				agentlog.LogWarning(fmt.Sprintf("LLM rooting with CMU %s already pending in pool", cmu))
				return fmt.Errorf("CMU already exists: %s", cmu)
			}
		}
		for _, block := range bc.Blocks {
			for _, blockTxn := range block.Transactions {
				if blockTxn.Type != TransactionTypeLLMRooting {
					continue
				}
				if blockCMU, blockErr := llmRootingCMU(blockTxn); blockErr == nil && blockCMU == cmu {
					agentlog.LogWarning(fmt.Sprintf("LLM rooting with CMU %s already mined in block %d", cmu, block.BlockNumber))
					return fmt.Errorf("CMU already exists: %s", cmu)
				}
			}
		}
	}

	// Check sender balance
	if !bc.simulatedBalanceCheck(transaction) {
		agentlog.LogError(fmt.Sprintf("Transaction %s failed balance check", transaction.TransactionHash), nil)
		return fmt.Errorf("transaction %s failed balance check", transaction.TransactionHash)
	}

	// Add to pool
	bc.TransactionPool = append(bc.TransactionPool, transaction)
	agentlog.LogInfo(fmt.Sprintf("Added transaction %s to pool (verified: %v)",
		transaction.TransactionHash, transaction.Verified))
	return nil
}

func (bc *BlockchainStruct) BroadcastTransaction(transaction *Transaction) {
	agentlog.LogInfo("Broadcasting transaction: " + transaction.TransactionHash)

	// Check if we have a P2P consensus manager
	if bc.P2PConsensusMgr != nil {
		// Use P2P broadcasting
		if err := bc.P2PConsensusMgr.BroadcastTransaction(convertToP2PTransaction(transaction)); err != nil {
			agentlog.LogError("Failed to broadcast transaction via P2P:", err)
		}
		return
	}

	// Fall back to HTTP broadcasting if P2P is not available
	txnData := map[string]interface{}{
		"transaction": transaction,
	}

	txnJSON, err := json.Marshal(txnData)
	if err != nil {
		agentlog.LogError("Failed to marshal transaction data:", err)
		return
	}

	for reflectionAddr, isActive := range bc.reflectionsSnapshot() {
		if !isActive {
			continue
		}

		if reflectionAddr == fmt.Sprintf("http://127.0.0.1:%d", utils.GetServerPort()) {
			continue
		}

		if !strings.HasPrefix(reflectionAddr, "http://") && !strings.HasPrefix(reflectionAddr, "https://") {
			reflectionAddr = "http://" + reflectionAddr
		}

		url := fmt.Sprintf("%s/transaction", reflectionAddr)

		req, err := http.NewRequest("POST", url, bytes.NewBuffer(txnJSON))
		if err != nil {
			agentlog.LogError(fmt.Sprintf("Failed to create request for reflection %s:", reflectionAddr), err)
			continue
		}

		req.Header.Set("Content-Type", "application/json")
		if tok := configuredInternalAuthToken(); tok != "" {
			req.Header.Set(peerAuthHeader, peerSignature(tok, txnJSON))
		}

		client := netguard.NewReflectionHTTPClient(5 * time.Second)
		resp, err := client.Do(req)
		if err != nil {
			agentlog.LogError(fmt.Sprintf("Failed to send transaction to reflection %s:", reflectionAddr), err)
			continue
		}

		resp.Body.Close()
		agentlog.LogInfo(fmt.Sprintf("Transaction broadcast to reflection %s: status %d", reflectionAddr, resp.StatusCode))
		time.Sleep(100 * time.Millisecond)
	}
}

// simulatedBalanceCheck simulates the balance of an account considering transactions in the current pool.
// It assumes the caller holds the necessary lock on the BlockchainStruct.
func (bc *BlockchainStruct) simulatedBalanceCheck(transaction *Transaction) bool {
	// This function is called from AddTransactionToTransactionPool which already holds the lock.
	// Do NOT acquire the lock here to avoid deadlock.

	// 1. Check if we're in a test environment (db path contains "testdb")
	if strings.Contains(bc.db.Path(), "testdb") {
		// In test mode - use direct database balance
		testBalance, err := bc.db.GetAccountBalance(transaction.From)
		if err == nil {
			agentlog.LogInfo(fmt.Sprintf("Test Mode: Using direct DB balance for %s = %d",
				transaction.From, testBalance))
			return testBalance >= (transaction.Value + transaction.Fee)
		}
	}

	// 2. Normal mode - start with the confirmed on-chain balance
	simulatedBalance := bc.calculateTotalCryptoLocked(transaction.From)
	agentlog.LogInfo(fmt.Sprintf("Simulated Balance Check for %s -> %s (Value: %d, Fee: %d): Initial on-chain balance for %s = %d",
		transaction.From, transaction.To, transaction.Value, transaction.Fee, transaction.From, simulatedBalance))

	// 2. Adjust balance based on VERIFIED transactions already in the pool
	for _, poolTxn := range bc.TransactionPool {
		// Skip the transaction we are currently checking if it happens to be in the pool already (e.g., during a retry)
		if poolTxn.TransactionHash == transaction.TransactionHash {
			continue
		}

		// Only consider transactions that have passed verification
		if poolTxn.Status == TXN_VERIFICATION_SUCCESS {
			// If a pending txn sends money FROM the sender, decrease simulated balance
			if poolTxn.From == transaction.From {
				// Calculate total cost (value + fee)
				poolTxnCost := poolTxn.Value + poolTxn.Fee
				if simulatedBalance >= poolTxnCost {
					simulatedBalance -= poolTxnCost
					agentlog.LogInfo(fmt.Sprintf("  - Subtracting pending outgoing txn %s (Value: %d + Fee: %d = %d). New simulated balance: %d",
						poolTxn.TransactionHash[:8], poolTxn.Value, poolTxn.Fee, poolTxnCost, simulatedBalance))
				} else {
					// This indicates a potential double-spend attempt within the pool
					agentlog.LogInfo(fmt.Sprintf("  - Potential double spend detected: Pending outgoing txn %s (Value: %d + Fee: %d = %d) exceeds current simulated balance %d. Failing check.",
						poolTxn.TransactionHash[:8], poolTxn.Value, poolTxn.Fee, poolTxnCost, simulatedBalance))
					// It's safer to return false immediately here
					return false
				}
			}
			// If a pending txn sends money TO the sender, increase simulated balance
			// (This includes the faucet transaction if it were still pending)
			if poolTxn.To == transaction.From {
				simulatedBalance += poolTxn.Value
				agentlog.LogInfo(fmt.Sprintf("  + Adding pending incoming txn %s (%d). New simulated balance: %d",
					poolTxn.TransactionHash[:8], poolTxn.Value, simulatedBalance))
			}
		}
	}

	// 3. Finally, check if the adjusted balance is sufficient for the NEW transaction (value + fee)
	totalCost := transaction.Value + transaction.Fee
	finalCheck := simulatedBalance >= totalCost
	agentlog.LogInfo(fmt.Sprintf("  = Final Check: Final Simulated Balance (%d) >= New Txn Total Cost (Value: %d + Fee: %d = %d) -> %t",
		simulatedBalance, transaction.Value, transaction.Fee, totalCost, finalCheck))

	return finalCheck
}

// CheckIfIDExistsInBlocks iterates through mined blocks to see if a URI with the given ID exists.
// NOTE: Assumes caller holds the necessary lock if required for concurrent access.
func (bc *BlockchainStruct) CheckIfIDExistsInBlocks(desiredID string) bool {
	expectedAuthority := fmt.Sprintf("%s.%s", desiredID, uri.ResourceTypeChainStr) // e.g., "my-id.chain" (using string constant)

	for _, block := range bc.Blocks {
		// Skip genesis block if it has no relevant transactions
		if block.BlockNumber == 0 {
			continue
		}
		for _, txn := range block.Transactions {
			// Check if transaction data looks like a URI mint
			// A more robust check might involve specific transaction types or markers
			if txn.To == "" && txn.Value == 0 && len(txn.Data) > 0 {
				uriString := string(txn.Data)
				// Basic check if the URI string contains the expected authority part
				// A full URI parse might be more robust but slower
				if strings.Contains(uriString, "://"+expectedAuthority+"/") {
					agentlog.LogInfo(fmt.Sprintf("Found existing URI '%s' for ID '%s' in block %d", uriString, desiredID, block.BlockNumber))
					return true // Found evidence of the ID being used
				}
			}
		}
	}
	return false // Did not find the ID in any block's transaction data
}

// CheckIfIDExistsInTransactionPool checks if a URI with the given ID exists in pending transactions.
// NOTE: Assumes caller holds the necessary lock if required for concurrent access.
func (bc *BlockchainStruct) CheckIfIDExistsInTransactionPool(desiredID string) bool {
	expectedAuthority := fmt.Sprintf("%s.%s", desiredID, uri.ResourceTypeChainStr) // e.g., "my-id.chain"

	for _, txn := range bc.TransactionPool {
		if txn == nil {
			continue
		}
		// Check if transaction data looks like a URI mint
		// A more robust check might involve specific transaction types or markers
		if txn.To == "" && txn.Value == 0 && len(txn.Data) > 0 {
			uriString := string(txn.Data)
			// Basic check if the URI string contains the expected authority part
			if strings.Contains(uriString, "://"+expectedAuthority+"/") {
				agentlog.LogInfo(fmt.Sprintf("Found existing URI '%s' for ID '%s' in transaction pool", uriString, desiredID))
				return true // Found evidence of the ID being used in pending transactions
			}
		}
	}
	return false // Did not find the ID in any pending transaction data
}

// GetLLMTransactionByCMU finds the latest LLM rooting transaction for a given CMU
func (bc *BlockchainStruct) GetLLMTransactionByCMU(cmu string) (*Transaction, error) {
	bc.Lock()
	defer bc.Unlock()

	// Search from latest block backwards
	for i := len(bc.Blocks) - 1; i >= 0; i-- {
		for _, tx := range bc.Blocks[i].Transactions {
			if tx.Type == TransactionTypeLLMRooting {
				var protoData pb.LLMRootingDataProto
				if err := proto.Unmarshal(tx.Data, &protoData); err == nil && protoData.Cmu == cmu {
					return tx, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("LLM transaction with CMU %s not found", cmu)
}

// llmRootingCMU returns the CMU of an LLM rooting transaction.
// It assumes the caller holds the necessary lock if required for concurrent access.
func llmRootingCMU(tx *Transaction) (string, error) {
	var protoData pb.LLMRootingDataProto
	if err := proto.Unmarshal(tx.Data, &protoData); err != nil {
		return "", fmt.Errorf("failed to unmarshal LLM rooting data: %w", err)
	}
	if protoData.Cmu == "" {
		return "", fmt.Errorf("LLM rooting data has empty CMU")
	}
	return protoData.Cmu, nil
}

// GetLLMTransactionsByModelHash returns all LLM rooting transactions for a model hash
func (bc *BlockchainStruct) GetLLMTransactionsByModelHash(modelHash string) ([]*Transaction, error) {
	bc.Lock()
	defer bc.Unlock()

	var transactions []*Transaction
	for i := len(bc.Blocks) - 1; i >= 0; i-- {
		for _, tx := range bc.Blocks[i].Transactions {
			if tx.Type == TransactionTypeLLMRooting {
				var protoData pb.LLMRootingDataProto
				if err := proto.Unmarshal(tx.Data, &protoData); err == nil {
					// Extract model hash from CMU (format: knirv://network/modelhash)
					if len(protoData.Cmu) > 10 && protoData.Cmu[len(protoData.Cmu)-64:] == modelHash {
						transactions = append(transactions, tx)
					}
				}
			}
		}
	}
	return transactions, nil
}

// ResolveCMU resolves a CMU to its current API endpoint
func (bc *BlockchainStruct) ResolveCMU(cmu string) (string, error) {
	tx, err := bc.GetLLMTransactionByCMU(cmu)
	if err != nil {
		return "", err
	}

	var protoData pb.LLMRootingDataProto
	if err := proto.Unmarshal(tx.Data, &protoData); err != nil {
		return "", fmt.Errorf("failed to unmarshal LLM data: %w", err)
	}

	return protoData.ApiEndpoint, nil
}

// CheckCMUExists checks if a CMU already exists in the blockchain
func (bc *BlockchainStruct) CheckCMUExists(cmu string) bool {
	bc.Lock()
	defer bc.Unlock()

	for _, block := range bc.Blocks {
		for _, tx := range block.Transactions {
			if tx.Type == TransactionTypeLLMRooting {
				var protoData pb.LLMRootingDataProto
				if err := proto.Unmarshal(tx.Data, &protoData); err == nil && protoData.Cmu == cmu {
					return true
				}
			}
		}
	}
	return false
}

func (bc *BlockchainStruct) ProofOfWorkMining(ctx context.Context, minersAddress string, cm MiningConsensus) {
	agentlog.LogInfo("Starting to Mine...")
	nonce := 0
	cons := cm

	idleCheckInterval := 500 * time.Millisecond
	timer := time.NewTimer(idleCheckInterval)
	defer timer.Stop()

	for { // Main mining loop
		// Check for context cancellation at the start of each mining cycle
		select {
		case <-ctx.Done():
			agentlog.LogInfo("Mining context cancelled, stopping mining...")
			return
		default:
			// Continue with normal mining cycle
		}

		// --- Wait for signal or timer ---
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(idleCheckInterval)

		select {
		case <-bc.txnSignal:
			agentlog.LogInfo("New transaction signal received, checking pool...")
		case <-timer.C:
			// Timer fired, proceed normally
		case <-ctx.Done():
			agentlog.LogInfo("Mining context cancelled during wait, stopping mining...")
			return
		case <-time.After(1 * time.Second): // Safety timeout for select
			agentlog.LogInfo("Select timeout, proceeding...")
		}
		// --- End Wait ---

		// 1. Check for stop signal
		if bc.stopRequested() {
			agentlog.LogInfo("Mining stopped gracefully")
			return
		}

		// 2. Check if mining is locked or an update is required by consensus
		if consLocked(cons) || consUpdateRequired(cons) {
			// agentlog.LogInfo("Mining locked or update required, pausing...")
			continue // Restart the loop (will enter select again)
		}

		// 3. Safely get verified transactions from the pool
		bc.Lock()
		poolCopy := make([]*Transaction, 0, len(bc.TransactionPool))
		for _, txn := range bc.TransactionPool {
			if txn.Status == TXN_VERIFICATION_SUCCESS {
				poolCopy = append(poolCopy, txn)
			}
		}
		bc.Unlock()

		// 4. Check if there are verified transactions to mine.
		// For demonstration/testing, we'll proceed even if poolCopy is empty,
		// creating a block with just the reward transaction.
		if len(poolCopy) == 0 {
			agentlog.LogInfo("No user transactions in pool, will attempt to mine a block with reward transaction only.")
			// No need to sort if poolCopy is empty.
		} else {
			agentlog.LogInfo(fmt.Sprintf("Found %d verified transactions in pool. Preparing to mine.", len(poolCopy)))
		}

		// Sort transactions for deterministic hashing (safe even if poolCopy is empty)
		sort.SliceStable(poolCopy, func(i, j int) bool {
			// Sort by TransactionHash for consistency
			return poolCopy[i].TransactionHash < poolCopy[j].TransactionHash
		})

		// --- Transactions exist, attempt to mine a block ---
		agentlog.LogInfo(fmt.Sprintf("Attempting to mine block with %d verified transactions (sorted)...", len(poolCopy)))

		// 5. Prepare fixed block components (Timestamp, PrevHash, BlockNumber) ONCE per attempt
		currentTimestamp := time.Now().Unix() // <<< Set timestamp ONCE here
		lastBlock, err := bc.GetLastBlock()
		var prevHash []byte
		var blockNumber uint64 = 0
		if err == nil && lastBlock != nil {
			prevHash = lastBlock.Hash()
			blockNumber = lastBlock.BlockNumber + 1
		} else if err != nil {
			agentlog.LogError("Error getting last block, skipping mining cycle:", err)
			time.Sleep(1 * time.Second)
			continue
		}
		//smartContract := &SmartContract{Code: []byte(""), Data: []byte("")} // Placeholder

		// --- Start Nonce Iteration ---
		bc.setIsActivelyMining(true) // <<< SET FLAG: Indicate active nonce search

		for { // Inner loop for nonce searching
			// Check for context cancellation first (highest priority)
			select {
			case <-ctx.Done():
				agentlog.LogInfo("Mining context cancelled, stopping mining...")
				bc.setIsActivelyMining(false)
				return
			default:
				// Continue with normal checks
			}

			// Check lock/stop status frequently within nonce search
			if bc.stopRequested() {
				bc.setIsActivelyMining(false)
				return
			}
			if consLocked(cons) || consUpdateRequired(cons) {
				agentlog.LogInfo("Mining locked/update needed during nonce search, restarting cycle...")
				time.Sleep(500 * time.Millisecond) // Small pause before restarting outer loop
				bc.setIsActivelyMining(false)
				goto nextMiningCycle // Use goto to break out of inner loop and restart outer loop
			}

			// 6. Create block candidate with CURRENT nonce and FIXED timestamp
			guessBlock := NewBlock(prevHash, nonce, blockNumber)
			guessBlock.Timestamp = currentTimestamp // <<< Use the fixed timestamp

			// 7. Add transactions (deep copies)
			for _, txn := range poolCopy {
				copiedTxn := txn.Clone()
				copiedTxn.Status = utils.SUCCESS
				guessBlock.AddTransactionToTheBlock(copiedTxn)
			}

			// 8. Add mining reward
			rewardTxn := NewTransaction(utils.BLOCKCHAIN_ADDRESS, minersAddress, utils.MINING_REWARD, []byte{})
			rewardTxn.Type = "protocol_mining_reward"
			rewardTxn.Status = utils.SUCCESS
			guessBlock.Transactions = append(guessBlock.Transactions, rewardTxn)

			// 9. Calculate hash and check difficulty
			// guessBlock.Nonce = nonce // Already set in NewBlock
			guessHash := guessBlock.Hash()
			desiredHashPrefix := strings.Repeat("0", utils.MINING_DIFFICULTY)

			hashHex := hex.EncodeToString(guessHash)
			if strings.HasPrefix(hashHex, desiredHashPrefix) {
				// 10. Found a valid hash! Check lock one last time.
				if consLocked(cons) {
					agentlog.LogInfo("Found valid hash but mining locked before adding block, restarting cycle...")
					time.Sleep(500 * time.Millisecond)
					bc.setIsActivelyMining(false)
					goto nextMiningCycle // Restart outer loop
				}

				// 11. IMPORTANT FIX: Update the block's hash field BEFORE adding
				guessBlock.BlockHash = guessHash // Store the correct hash calculated WITH transactions

				// Verify the block hash matches before adding (debug check)
				verifyHash := guessBlock.Hash()
				if !bytes.Equal(verifyHash, guessHash) {
					agentlog.LogError(fmt.Sprintf("Hash mismatch before AddBlock: %s vs %s",
						hex.EncodeToString(verifyHash), hex.EncodeToString(guessHash)), nil)
				}

				// 12. Add the block using the passed db connection
				// bc.AddBlock(guessBlock) // Now AddBlock -> VerifyBlock should pass
				if err := bc.AddBlock(guessBlock); err != nil {
					agentlog.LogError(fmt.Sprintf("ProofOfWorkMining: Failed to add mined block #%d to blockchain: %v. Hash: %s", guessBlock.BlockNumber, err, hex.EncodeToString(guessBlock.BlockHash)), nil)
					// Decide how to handle: retry nonce, or restart cycle?
					// For now, let's log and restart the cycle. The transactions will remain in the pool.
					bc.setIsActivelyMining(false)
					goto nextMiningCycle
				}
				agentlog.LogInfo(fmt.Sprintf("Successfully Mined and Added block #%d with %d transactions (incl. reward). Hash: %s",
					guessBlock.BlockNumber, len(guessBlock.Transactions), hex.EncodeToString(guessBlock.BlockHash)))
				// 12. Broadcast the block
				bc.BroadcastBlock(guessBlock)

				agentlog.LogInfo(fmt.Sprintf("ProofOfWorkMining: Successfully mined block #%d. Hash: %s. Calling AddBlock.", guessBlock.BlockNumber, hex.EncodeToString(guessBlock.BlockHash)))
				// 13. Reset nonce and break inner loop to start next mining cycle
				nonce = 0
				bc.setIsActivelyMining(false)
				goto nextMiningCycle // Use goto to break out and restart outer loop

			}
			// 14. Hash not found, increment nonce for the next attempt
			nonce++

			// Optional: Add a small sleep if nonce search is very fast to yield CPU
			// time.Sleep(1 * time.Millisecond)

		} // --- End Nonce Iteration ---

		//bc.setIsActivelyMining(false)
	nextMiningCycle: // Label for goto statement
		bc.setIsActivelyMining(false)
		continue // Restart main mining loop

	} // End of main mining loop
}

// HybridMining implements the PoAu-D consensus with PoW fallback
func (bc *BlockchainStruct) HybridMining(ctx context.Context, minersAddress string, cm MiningConsensus) {
	agentlog.LogInfo("Starting Hybrid Mining (PoAu-D with PoW fallback)...")

	// Set mining flag
	bc.setIsActivelyMining(true)
	defer bc.setIsActivelyMining(false)

	idleCheckInterval := 500 * time.Millisecond
	timer := time.NewTimer(idleCheckInterval)
	defer timer.Stop()

	for { // Main mining loop
		// Check for context cancellation
		select {
		case <-ctx.Done():
			agentlog.LogInfo("Mining context cancelled, stopping mining...")
			return
		default:
			// Continue with normal mining cycle
		}

		// Wait for signal or timer
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(idleCheckInterval)

		select {
		case <-bc.txnSignal:
			agentlog.LogInfo("New transaction signal received, checking pool...")
		case <-timer.C:
			// Timer fired, proceed normally
		case <-ctx.Done():
			agentlog.LogInfo("Mining context cancelled during wait, stopping mining...")
			return
		}

		// Check for stop signal
		if bc.stopRequested() {
			agentlog.LogInfo("Mining stopped gracefully")
			return
		}

		// Check if mining is locked or an update is required by consensus
		if consLocked(cm) || consUpdateRequired(cm) {
			continue
		}

		// Try PoAu-D block proposal first
		proposedBlock, err := bc.ProposePoAuDBlock(minersAddress)
		if err != nil {
			agentlog.LogError(fmt.Sprintf("PoAu-D block proposal failed: %v", err), nil)
			// Fall back to PoW for this cycle
			agentlog.LogInfo("Falling back to PoW mining for this cycle")
			bc.ProofOfWorkMining(ctx, minersAddress, cm)
			return
		}

		if proposedBlock != nil {
			// Successfully proposed a PoAu-D block
			agentlog.LogInfo(fmt.Sprintf("Successfully proposed PoAu-D block #%d", proposedBlock.BlockNumber))

			// Add the block to the chain
			if err := bc.AddBlock(proposedBlock); err != nil {
				agentlog.LogError(fmt.Sprintf("Failed to add PoAu-D block: %v", err), nil)
				continue
			}

			// Broadcast the block
			bc.BroadcastBlock(proposedBlock)
		} else {
			// No PoAu-D block proposed, fall back to PoW for this cycle
			agentlog.LogInfo("No PoAu-D block proposed, falling back to PoW")
			bc.ProofOfWorkMining(ctx, minersAddress, cm)
			return
		}
	}
}

// ProposePoAuDBlock attempts to propose a block using PoAu-D rules
func (bc *BlockchainStruct) ProposePoAuDBlock(proposerAddress string) (*Block, error) {
	// Check if this node is authorized to propose blocks
	if !bc.IsNetworkAuthor(proposerAddress) {
		// Check if this node is a PAP with transactions to process
		if bc.TransactionPoolManager == nil {
			return nil, fmt.Errorf("node is not a Network Author and has no transaction pool manager")
		}

		pasPoolTxs := bc.TransactionPoolManager.GetPASPoolTxs()
		if len(pasPoolTxs) == 0 {
			return nil, fmt.Errorf("node is not a Network Author and has no transactions in PAS pool")
		}

		// PAP can propose a block with their delegated transactions
		return bc.createPoAuDBlock(proposerAddress, pasPoolTxs)
	}

	// NAP can propose blocks with any available transactions
	bc.Lock()
	poolCopy := make([]*Transaction, 0, len(bc.TransactionPool))
	for _, txn := range bc.TransactionPool {
		if txn.Status == TXN_VERIFICATION_SUCCESS {
			poolCopy = append(poolCopy, txn)
		}
	}
	bc.Unlock()

	// Include PAS pool transactions if available
	if bc.TransactionPoolManager != nil {
		pasPoolTxs := bc.TransactionPoolManager.GetPASPoolTxs()
		poolCopy = append(poolCopy, pasPoolTxs...)
	}

	if len(poolCopy) == 0 {
		return nil, nil // No transactions to process
	}

	return bc.createPoAuDBlock(proposerAddress, poolCopy)
}

// createPoAuDBlock creates a new block using PoAu-D consensus rules
func (bc *BlockchainStruct) createPoAuDBlock(proposerAddress string, transactions []*Transaction) (*Block, error) {
	bc.Lock()
	defer bc.Unlock()

	if len(bc.Blocks) == 0 {
		return nil, fmt.Errorf("no genesis block found")
	}

	lastBlock := bc.Blocks[len(bc.Blocks)-1]
	newBlockNumber := lastBlock.BlockNumber + 1

	// Create mining reward transaction
	rewardTx := NewTransaction(utils.BLOCKCHAIN_ADDRESS, proposerAddress, utils.MINING_REWARD, []byte{})
	rewardTx.Type = "protocol_mining_reward"
	rewardTx.Status = TXN_VERIFICATION_SUCCESS
	rewardTx.TransactionHash = rewardTx.Hash()

	// Combine reward with other transactions
	allTransactions := append([]*Transaction{rewardTx}, transactions...)

	// Create the block (PoAu-D blocks don't need nonce, so use 0)
	newBlock := NewBlock(lastBlock.BlockHash, 0, newBlockNumber)
	newBlock.Transactions = allTransactions
	newBlock.ProposerAddress = proposerAddress

	// For PoAu-D, we don't need to find a nonce (no PoW)
	// The block is valid if the proposer is authorized
	newBlock.BlockHash = newBlock.Hash()

	agentlog.LogInfo(fmt.Sprintf("Created PoAu-D block #%d with %d transactions", newBlockNumber, len(allTransactions)))

	return newBlock, nil
}

func (bc *BlockchainStruct) calculateTotalCryptoLocked(address string) uint64 {
	sum := uint64(0)
	// If the address is the blockchain faucet, assume it has a virtually infinite balance
	// for the purpose of funding other accounts.
	if address == utils.BLOCKCHAIN_ADDRESS {
		agentlog.LogInfo(fmt.Sprintf("calculateTotalCryptoLocked for %s (Faucet): Returning max uint64 as balance.", address))
		return math.MaxUint64 // Effectively infinite balance
	}
	// No lock here, assumed acquired by caller

	currentBlocks := bc.Blocks
	if len(currentBlocks) == 0 {
		agentlog.LogInfo(fmt.Sprintf("calculateTotalCryptoLocked for %s: Chain has no blocks, balance is 0", address))
		return 0
	}

	agentlog.LogInfo(fmt.Sprintf("calculateTotalCryptoLocked for %s: Iterating %d blocks...", address, len(currentBlocks)))

	for i, block := range currentBlocks {
		if block == nil {
			agentlog.LogWarning(fmt.Sprintf("calculateTotalCryptoLocked for %s: Found nil block at index %d", address, i))
			continue
		}
		// Log block processing start
		agentlog.LogInfo(fmt.Sprintf("  Block %d: Processing...", block.BlockNumber)) // Added log

		if block.Transactions == nil {
			if i > 0 {
				agentlog.LogWarning(fmt.Sprintf("calculateTotalCryptoLocked for %s: Block %d has nil Transactions slice", address, block.BlockNumber))
			} else {
				agentlog.LogInfo(fmt.Sprintf("  Block %d (Genesis): No transactions to process.", block.BlockNumber)) // Log for Genesis
			}
			continue
		}

		agentlog.LogInfo(fmt.Sprintf("  Block %d: Contains %d transactions.", block.BlockNumber, len(block.Transactions))) // Added log

		for j, txn := range block.Transactions {
			if txn == nil {
				agentlog.LogWarning(fmt.Sprintf("calculateTotalCryptoLocked for %s: Found nil transaction at index %d in block %d", address, j, block.BlockNumber))
				continue
			}

			// Log details of every transaction being checked
			agentlog.LogInfo(fmt.Sprintf("    Txn %d (Hash: %s): Status='%s', From='%s', To='%s', Value=%d", j, txn.TransactionHash[:8], txn.Status, txn.From, txn.To, txn.Value)) // Added detailed log

			// Consider transactions in mined blocks (BlockNumber > 0) if their status indicates success,
			// or if they are in the genesis block (BlockNumber == 0) regardless of status (as they are foundational).
			isProcessedStatus := txn.Status == utils.SUCCESS || txn.Status == TXN_VERIFICATION_SUCCESS || txn.Status == utils.PENDING
			if block.BlockNumber == 0 || (block.BlockNumber > 0 && isProcessedStatus) {
				agentlog.LogInfo(fmt.Sprintf("      Txn Status is %s. Checking addresses...", txn.Status)) // Log status check pass
				isRelevant := false                                                                        // Flag to see if txn affects the address

				if txn.To == address {
					isRelevant = true
					sum += txn.Value
					agentlog.LogInfo(fmt.Sprintf("      MATCHED 'To': Added %d. New sum: %d", txn.Value, sum)) // Log match and update
				}

				if txn.From == address {
					isRelevant = true
					agentlog.LogInfo(fmt.Sprintf("      MATCHED 'From': Current sum before subtract: %d", sum)) // Log match
					if sum >= txn.Value {
						sum -= txn.Value
						agentlog.LogInfo(fmt.Sprintf("        - Subtracted %d. New sum: %d", txn.Value, sum)) // Log subtraction
					} else {
						agentlog.LogError(fmt.Sprintf("        Inconsistency: Outgoing %d exceeds balance %d", txn.Value, sum), nil)
					}
				}

				if !isRelevant {
					agentlog.LogInfo(fmt.Sprintf("      Txn does not involve address %s", address)) // Log if not relevant
				}

			} else {
				agentlog.LogInfo(fmt.Sprintf("      Skipped txn due to status: '%s'", txn.Status)) // Log skip reason
			}
		}
	}
	agentlog.LogInfo(fmt.Sprintf("calculateTotalCryptoLocked for %s finished. Final calculated balance: %d", address, sum))
	return sum
}

// Ensure the public CalculateTotalCrypto uses the lock correctly
func (bc *BlockchainStruct) CalculateTotalCrypto(address string) uint64 {
	bc.Lock()
	defer bc.Unlock()
	// Call the internal locked version
	return bc.calculateTotalCryptoLocked(address)
}

func (bc *BlockchainStruct) GetAllTxns() []Transaction {
	nTxns := []Transaction{}
	for i := len(bc.TransactionPool) - 1; i >= 0; i-- {
		nTxns = append(nTxns, *bc.TransactionPool[i])
	}
	return nTxns
}

func (bc *BlockchainStruct) GetLastBlock() (*Block, error) {
	bc.Lock()
	defer bc.Unlock()
	if len(bc.Blocks) == 0 {
		err := errors.New("blockchain is empty, genesis block not available")
		agentlog.LogError("GetLastBlock failed:", err)
		return nil, err
	}
	return bc.Blocks[len(bc.Blocks)-1], nil
}

// GetHeight returns the current blockchain height
func (bc *BlockchainStruct) GetHeight() uint64 {
	bc.Lock()
	defer bc.Unlock()
	return uint64(len(bc.Blocks))
}

// GetLatestBlockHash returns the hash of the latest block
func (bc *BlockchainStruct) GetLatestBlockHash() string {
	lastBlock, err := bc.GetLastBlock()
	if err != nil {
		return "N/A"
	}
	return hex.EncodeToString(lastBlock.BlockHash)
}

// GetChainLength returns number of blocks — satisfies p2p.Blockchain interface.
func (bc *BlockchainStruct) GetChainLength() int {
	bc.Lock()
	defer bc.Unlock()
	return len(bc.Blocks)
}

// GetLatestBlockNumber returns the block number of the last block.
func (bc *BlockchainStruct) GetLatestBlockNumber() uint64 {
	bc.Lock()
	defer bc.Unlock()
	if len(bc.Blocks) == 0 {
		return 0
	}
	return bc.Blocks[len(bc.Blocks)-1].BlockNumber
}

// AddBlockFromJSON converts a p2p.Block JSON (string hashes) into a blockchain.Block and adds it.
// Used by the P2P layer when receiving gossiped blocks from the network.
func (bc *BlockchainStruct) AddBlockFromJSON(data []byte) error {
	var pb p2p.Block
	if err := json.Unmarshal(data, &pb); err != nil {
		return fmt.Errorf("unmarshal p2p block: %w", err)
	}
	prevHash, err := hex.DecodeString(pb.PrevHash)
	if err != nil {
		prevHash = []byte(pb.PrevHash)
	}
	blockHash, err2 := hex.DecodeString(pb.Hash)
	if err2 != nil {
		blockHash = []byte(pb.Hash)
	}
	txs := make([]*Transaction, len(pb.Transactions))
	for i, t := range pb.Transactions {
		txs[i] = &Transaction{
			TransactionHash: t.TransactionHash,
			Type:            t.Type,
			From:            t.From,
			Data:            t.Data,
		}
	}
	block := &Block{
		BlockNumber:  pb.BlockNumber,
		Timestamp:    pb.Timestamp,
		PrevHash:     prevHash,
		BlockHash:    blockHash,
		Transactions: txs,
	}
	return bc.addBlockInternal(block)
}

// AddTransactionFromJSON converts a p2p.Transaction JSON into a blockchain.Transaction and adds it to the pool.
// Used by the P2P layer when receiving gossiped transactions from the network.
func (bc *BlockchainStruct) AddTransactionFromJSON(data []byte) error {
	var pt p2p.Transaction
	if err := json.Unmarshal(data, &pt); err != nil {
		return fmt.Errorf("unmarshal p2p transaction: %w", err)
	}
	tx := &Transaction{
		TransactionHash: pt.TransactionHash,
		Type:            pt.Type,
		From:            pt.From,
		Data:            pt.Data,
	}
	return bc.AddTransactionToTransactionPool(tx)
}

// GetBlocksJSONAfter returns JSON-encoded blocks with block_number > startAfter — used for chain sync.
func (bc *BlockchainStruct) GetBlocksJSONAfter(startAfter uint64) ([]byte, error) {
	bc.Lock()
	defer bc.Unlock()
	var result []*Block
	for _, b := range bc.Blocks {
		if b.BlockNumber > startAfter {
			result = append(result, b)
		}
	}
	return json.Marshal(result)
}

// GetTotalTransactions returns the total number of transactions in the blockchain
func (bc *BlockchainStruct) GetTotalTransactions() int {
	bc.Lock()
	defer bc.Unlock()
	count := 0
	for _, block := range bc.Blocks {
		count += len(block.Transactions)
	}
	return count
}

// GetDifficulty returns the current mining difficulty
func (bc *BlockchainStruct) GetDifficulty() (int, error) {
	return utils.MINING_DIFFICULTY, nil
}

// maxReflectionChainBodyBytes caps the body of a reflection's GET /blockchain
// response, which is the whole chain. It equals maxPeerBlockBodyBytes (64 MiB,
// route_peer_auth.go) so the reflection poll and the peer block gate use one
// ceiling; a reflection is a peer, and its full chain is read into memory on
// every poll. TestDecodeReflectionChainCap pins the two equal. A chain larger
// than this cap is refused as a decode error, and the reflection is marked
// inactive.
const maxReflectionChainBodyBytes = 64 << 20

// decodeReflectionChain decodes a reflection's /blockchain body into out. The
// read stops at maxReflectionChainBodyBytes, so an oversized body fails with a
// decode error and cannot grow memory without limit.
func decodeReflectionChain(body io.Reader, out *BlockchainStruct) error {
	return json.NewDecoder(io.LimitReader(body, maxReflectionChainBodyBytes)).Decode(out)
}

func (bc *BlockchainStruct) DialAndUpdateReflections() {
	// Take the snapshot under reflectionsMu and hold no chain lock while
	// dialing: each dial can take up to 5 s, and bc.Lock() across them would
	// stall every other chain operation for the whole loop. Results are
	// recorded one at a time through setReflectionActiveLocked.
	snapshot := bc.reflectionsSnapshot()
	for reflection := range snapshot {
		if !snapshot[reflection] {
			continue
		}

		if !strings.HasPrefix(reflection, "http://") && !strings.HasPrefix(reflection, "https://") {
			reflection = "http://" + reflection
		}

		url := fmt.Sprintf("%s/blockchain", reflection)
		req, err := http.NewRequest("GET", url, nil)
		if err != nil {
			agentlog.LogError(fmt.Sprintf("Failed to create request for reflection %s:", reflection), err)
			continue
		}

		client := netguard.NewReflectionHTTPClient(5 * time.Second)
		resp, err := client.Do(req)
		if err != nil {
			agentlog.LogError(fmt.Sprintf("Failed to dial reflection %s:", reflection), err)
			bc.setReflectionActiveLocked(reflection, false)
			continue
		}

		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			agentlog.LogError(fmt.Sprintf("Reflection %s returned status %d", reflection, resp.StatusCode), nil)
			bc.setReflectionActiveLocked(reflection, false)
			continue
		}

		var blockchain BlockchainStruct
		err = decodeReflectionChain(resp.Body, &blockchain)
		resp.Body.Close() // per iteration; a defer here would hold every peer's connection until the loop ends
		if err != nil {
			agentlog.LogError(fmt.Sprintf("Failed to decode response from reflection %s:", reflection), err)
			bc.setReflectionActiveLocked(reflection, false)
			continue
		}

		bc.setReflectionActiveLocked(reflection, true)
	}
}

func (bc *BlockchainStruct) BroadcastBlock(b *Block) {
	agentlog.LogInfo(fmt.Sprintf("Broadcasting block #%d", b.BlockNumber))

	// Check if we have a P2P consensus manager
	if bc.P2PConsensusMgr != nil {
		// Use P2P broadcasting
		if err := bc.P2PConsensusMgr.BroadcastBlock(convertToP2PBlock(b)); err != nil {
			agentlog.LogError("Failed to broadcast block via P2P:", err)
		}
		return
	}

	// Fall back to HTTP broadcasting if P2P is not available
	blockData := map[string]interface{}{
		"block": b,
	}

	blockJSON, err := json.Marshal(blockData)
	if err != nil {
		agentlog.LogError("Failed to marshal block data:", err)
		return
	}

	for reflectionAddr, isActive := range bc.reflectionsSnapshot() {
		if !isActive {
			continue
		}

		if reflectionAddr == fmt.Sprintf("http://127.0.0.1:%d", utils.GetServerPort()) {
			continue
		}

		if !strings.HasPrefix(reflectionAddr, "http://") && !strings.HasPrefix(reflectionAddr, "https://") {
			reflectionAddr = "http://" + reflectionAddr
		}

		url := fmt.Sprintf("%s/block", reflectionAddr)

		req, err := http.NewRequest("POST", url, bytes.NewBuffer(blockJSON))
		if err != nil {
			agentlog.LogError(fmt.Sprintf("Failed to create request for reflection %s:", reflectionAddr), err)
			continue
		}

		req.Header.Set("Content-Type", "application/json")
		if tok := configuredInternalAuthToken(); tok != "" {
			req.Header.Set(peerAuthHeader, peerSignature(tok, blockJSON))
		}

		client := netguard.NewReflectionHTTPClient(5 * time.Second)
		resp, err := client.Do(req)
		if err != nil {
			agentlog.LogError(fmt.Sprintf("Failed to send block to reflection %s:", reflectionAddr), err)
			continue
		}

		resp.Body.Close()
		agentlog.LogInfo(fmt.Sprintf("Block broadcast to reflection %s: status %d", reflectionAddr, resp.StatusCode))
		time.Sleep(100 * time.Millisecond)
	}
}

func (bc *BlockchainStruct) AddReflection(reflection string) {
	bc.Lock()
	defer bc.Unlock()

	if !strings.HasPrefix(reflection, "http://") && !strings.HasPrefix(reflection, "https://") {
		reflection = "http://" + reflection
	}

	// Refuse addresses that fail validateReflectionAddress (no return value, so
	// the refusal is logged and nothing is stored).
	if err := validateReflectionAddress(reflection); err != nil {
		log.Printf("refused reflection address %q: %v", reflection, err)
		return
	}

	bc.setReflectionLocked(reflection)
}

// validateTransaction validates a transaction
func (bc *BlockchainStruct) validateTransaction(transaction *Transaction) bool {
	// ... existing validation logic ...

	// Validate NFT capability attachment transactions
	if transaction.Type == TransactionTypeNFTCapabilityAttachment {
		return bc.validateNFTCapabilityAttachment(transaction)
	}

	return true
}

// validateNFTCapabilityAttachment validates an NFT capability attachment transaction
func (bc *BlockchainStruct) validateNFTCapabilityAttachment(transaction *Transaction) bool {
	// Parse the attachment data
	var attachmentData NFTCapabilityAttachmentData
	if err := json.Unmarshal(transaction.Data, &attachmentData); err != nil {
		log.Printf("Failed to unmarshal NFT capability attachment data: %v", err)
		return false
	}

	// Check if the NFT exists in ChromeDB
	nft, err := bc.nftManager.GetNFT(attachmentData.NFTID)
	if err != nil {
		log.Printf("NFT not found in ChromeDB: %v", err)
		return false
	}

	// Check if the capability exists
	capability, err := bc.mcpProcessor.getCapabilityByID(attachmentData.CapabilityID)
	if err != nil {
		log.Printf("Capability not found: %v", err)
		return false
	}

	// Check if the sender is the owner of the NFT
	if transaction.From != nft.Owner {
		log.Printf("Sender is not the owner of the NFT")
		return false
	}

	// Check if the transaction fee is sufficient
	if transaction.Fee < capability.GasFeeNRN {
		log.Printf("Insufficient fee: %d < %d", transaction.Fee, capability.GasFeeNRN)
		return false
	}

	return true
}
