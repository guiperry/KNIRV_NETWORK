package tunnel

import (
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"
)

// DefaultNodeLeaseTTL is how long a node registration stays valid without a
// renewal. HTTP registrations are renewed by re-registering; raw control
// registrations are renewed by PING. Override with KNIRV_TUNNEL_LEASE_TTL.
const DefaultNodeLeaseTTL = 60 * time.Minute

// RegistryManager manages node registrations and resource mappings
type RegistryManager struct {
	nodes             map[string]*NodeInfo
	chainIdToPeerId   map[string]string
	tunneledResources map[string]string // resourceId -> devId
	// leases maps devId -> lease expiry for every registration that expires.
	// Bootnodes have no entry and never expire.
	leases   map[string]time.Time
	leaseTTL time.Duration
	// now is injectable so lease expiry can be tested without sleeping.
	now    func() time.Time
	mu     sync.RWMutex
	logger *zap.Logger

	// directory publishes and resolves signed resource records across gateways
	// (M5-2a). Nil until SetResourceDirectory is called; see resource_directory.go.
	directory ResourceDirectory
}

// NewRegistryManager creates a new registry manager
func NewRegistryManager(logger *zap.Logger) *RegistryManager {
	return &RegistryManager{
		nodes:             make(map[string]*NodeInfo),
		chainIdToPeerId:   make(map[string]string),
		tunneledResources: make(map[string]string),
		leases:            make(map[string]time.Time),
		leaseTTL:          DefaultNodeLeaseTTL,
		now:               time.Now,
		logger:            logger,
	}
}

// SetLeaseTTL sets the lease duration applied on the next registration or
// renewal. A value <= 0 disables expiry for new registrations.
func (rm *RegistryManager) SetLeaseTTL(ttl time.Duration) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.leaseTTL = ttl
}

// LeaseTTL returns the configured lease duration.
func (rm *RegistryManager) LeaseTTL() time.Duration {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	return rm.leaseTTL
}

// setLeaseLocked (re)starts the lease for devId. Callers hold rm.mu.
func (rm *RegistryManager) setLeaseLocked(devId string) {
	if rm.leaseTTL <= 0 {
		delete(rm.leases, devId)
		return
	}
	rm.leases[devId] = rm.now().Add(rm.leaseTTL)
}

// RenewControlSocketLease extends the lease of the node registered on the
// given control socket. It is called on every PING. A socket that does not
// own a registration is ignored.
//
// A lease that has already lapsed is not revived: the registration stays
// released by the next ExpireLeases sweep and the method returns true so the
// caller can close the socket. The client then has to IDENTIFY again.
func (rm *RegistryManager) RenewControlSocketLease(controlSocketId string) (lapsed bool) {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	if controlSocketId == "" {
		return false
	}
	for devId, nodeInfo := range rm.nodes {
		if nodeInfo.ControlSocketID == controlSocketId {
			if expiresAt, ok := rm.leases[devId]; ok && !rm.now().Before(expiresAt) {
				return true
			}
			rm.setLeaseLocked(devId)
			return false
		}
	}
	return false
}

// ExpireLeases releases every registration whose lease has lapsed. Releasing a
// node removes the node entry and every chainId mapping that devId owns, so
// another device may claim that chainId afterwards. It returns the number of
// registrations released. A node with a live control socket is released only
// when it has stopped PINGing for a full lease, because PING renews the lease.
func (rm *RegistryManager) ExpireLeases() int {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	now := rm.now()
	released := 0
	for devId, expiresAt := range rm.leases {
		if now.Before(expiresAt) {
			continue
		}
		delete(rm.leases, devId)
		nodeInfo, ok := rm.nodes[devId]
		if !ok {
			continue
		}
		delete(rm.nodes, devId)
		for chainId, owner := range rm.chainIdToPeerId {
			if owner == devId {
				delete(rm.chainIdToPeerId, chainId)
			}
		}
		released++
		rm.logger.Info("Node registration lease expired",
			zap.String("devId", devId),
			zap.String("chainId", nodeInfo.ChainID),
			zap.Bool("controlSocket", nodeInfo.ControlSocketID != ""))
	}
	return released
}

// claimChainLocked checks a chainId claim under rm.mu. Callers hold the write
// lock and must not write a node or mapping when allowed is false.
func (rm *RegistryManager) claimChainLocked(devId, chainId string) (owner string, allowed bool) {
	if chainId == "" {
		return "", true
	}
	if existing, exists := rm.chainIdToPeerId[chainId]; exists && existing != devId {
		return existing, false
	}
	return "", true
}

// RegisterNodeViaControlSocket registers a node via a raw control socket.
// A chainId held by a different devId is refused without writing a node or
// mapping; the caller reports the refusal on the control channel.
func (rm *RegistryManager) RegisterNodeViaControlSocket(devId, chainId, internalIp string, internalP2pPort int, nodeType, controlSocketId, serverPublicHost string, publicRelayPort int) (*NodeInfo, bool) {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	if owner, allowed := rm.claimChainLocked(devId, chainId); !allowed {
		rm.logger.Warn("Chain ID claim rejected via control socket",
			zap.String("chainId", chainId),
			zap.String("claimingDevId", devId),
			zap.String("ownerDevId", owner))
		return nil, false
	}

	nodeInfo := &NodeInfo{
		DevID:           devId,
		ChainID:         chainId,
		InternalIP:      internalIp,
		InternalP2PPort: internalP2pPort,
		Type:            nodeType,
		LastSeen:        time.Now(),
		ControlSocketID: controlSocketId,
		IsTunneled:      true,
		PublicRelayURL:  fmt.Sprintf("tcp://%s:%d/p2p_tunnel/%s", serverPublicHost, publicRelayPort, devId),
	}

	rm.nodes[devId] = nodeInfo
	if chainId != "" {
		rm.chainIdToPeerId[chainId] = devId
	}
	rm.setLeaseLocked(devId)

	rm.logger.Info("Node registered via control socket",
		zap.String("devId", devId),
		zap.String("chainId", chainId),
		zap.String("type", nodeType))

	return nodeInfo, true
}

func (rm *RegistryManager) RegisterNodeViaTunnelAPI(devId, chainId, internalIp string, internalP2pPort int, nodeType, serverPublicHost string, publicRelayPort int) (*NodeInfo, bool) {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	if owner, allowed := rm.claimChainLocked(devId, chainId); !allowed {
		rm.logger.Warn("Chain ID claim rejected",
			zap.String("chainId", chainId),
			zap.String("claimingDevId", devId),
			zap.String("ownerDevId", owner))
		return nil, false
	}

	nodeInfo := &NodeInfo{
		DevID:           devId,
		ChainID:         chainId,
		InternalIP:      internalIp,
		InternalP2PPort: internalP2pPort,
		Type:            nodeType,
		LastSeen:        time.Now(),
		ControlSocketID: "",
		IsTunneled:      true,
		PublicRelayURL:  fmt.Sprintf("tcp://%s:%d/p2p_tunnel/%s", serverPublicHost, publicRelayPort, devId),
	}

	rm.nodes[devId] = nodeInfo
	if chainId != "" {
		rm.chainIdToPeerId[chainId] = devId
	}
	rm.setLeaseLocked(devId)

	rm.logger.Info("Node registered via tunnel API",
		zap.String("devId", devId),
		zap.String("chainId", chainId),
		zap.String("type", nodeType))

	return nodeInfo, true
}

// RegisterNodeViaAPI registers a node via HTTP API. A chainId held by a
// different devId is refused without writing a node or mapping; the caller
// reports the refusal on the HTTP channel.
func (rm *RegistryManager) RegisterNodeViaAPI(devId, chainId, publicIp string, publicP2pPort int, nodeType string) (*NodeInfo, bool) {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	if owner, allowed := rm.claimChainLocked(devId, chainId); !allowed {
		rm.logger.Warn("Chain ID claim rejected via API",
			zap.String("chainId", chainId),
			zap.String("claimingDevId", devId),
			zap.String("ownerDevId", owner))
		return nil, false
	}

	nodeInfo := &NodeInfo{
		DevID:         devId,
		ChainID:       chainId,
		PublicIP:      publicIp,
		PublicP2PPort: publicP2pPort,
		Type:          nodeType,
		LastSeen:      time.Now(),
		IsTunneled:    false,
	}

	rm.nodes[devId] = nodeInfo
	if chainId != "" {
		rm.chainIdToPeerId[chainId] = devId
	}
	rm.setLeaseLocked(devId)

	rm.logger.Info("Node registered via API",
		zap.String("devId", devId),
		zap.String("chainId", chainId),
		zap.String("type", nodeType))

	return nodeInfo, true
}

// MapTunneledResource maps a resource ID to a dev ID
func (rm *RegistryManager) MapTunneledResource(resourceId, devId string) string {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	rm.tunneledResources[resourceId] = devId
	return resourceId
}

// GetPeerIdForTunneledResource gets the dev ID for a tunneled resource
func (rm *RegistryManager) GetPeerIdForTunneledResource(resourceId string) string {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	return rm.tunneledResources[resourceId]
}

// GetNodeByPeerId gets a node by peer ID
func (rm *RegistryManager) GetNodeByPeerId(devId string) *NodeInfo {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	return rm.nodes[devId]
}

// GetNodeByChainId gets a node by chain ID
func (rm *RegistryManager) GetNodeByChainId(chainId string) *NodeInfo {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	devId := rm.chainIdToPeerId[chainId]
	if devId == "" {
		return nil
	}

	return rm.nodes[devId]
}

// GetAllNodes gets all registered nodes
func (rm *RegistryManager) GetAllNodes() []*NodeInfo {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	nodes := make([]*NodeInfo, 0, len(rm.nodes))
	for _, node := range rm.nodes {
		nodes = append(nodes, node)
	}

	return nodes
}

// DeregisterNodeByControlSocket deregisters a node by control socket ID
func (rm *RegistryManager) DeregisterNodeByControlSocket(controlSocketId string) {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	for devId, nodeInfo := range rm.nodes {
		if nodeInfo.ControlSocketID == controlSocketId {
			delete(rm.nodes, devId)
			delete(rm.leases, devId)
			if nodeInfo.ChainID != "" && rm.chainIdToPeerId[nodeInfo.ChainID] == devId {
				delete(rm.chainIdToPeerId, nodeInfo.ChainID)
			}
			rm.logger.Info("Node deregistered",
				zap.String("devId", devId),
				zap.String("controlSocketId", controlSocketId))
			break
		}
	}
}

// UpdateNodeLastSeen updates the last seen time for a node
func (rm *RegistryManager) UpdateNodeLastSeen(devId string) {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	if node, exists := rm.nodes[devId]; exists {
		node.LastSeen = time.Now()
	}
}

// RegisterBootnode registers a bootnode for DVE installation. It uses the
// same atomic chain ownership rule as the other registration paths.
func (rm *RegistryManager) RegisterBootnode(nodeID, chainID, ip string, port int) error {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	if owner, allowed := rm.claimChainLocked(nodeID, chainID); !allowed {
		rm.logger.Warn("Chain ID claim rejected for bootnode",
			zap.String("chainId", chainID),
			zap.String("claimingDevId", nodeID),
			zap.String("ownerDevId", owner))
		return fmt.Errorf("chainId %q already registered to another device", chainID)
	}

	nodeInfo := &NodeInfo{
		DevID:         nodeID,
		ChainID:       chainID,
		PublicIP:      ip,
		PublicP2PPort: port,
		Type:          "bootnode",
		LastSeen:      time.Now(),
		IsTunneled:    false,
		IsBootnode:    true,
	}

	rm.nodes[nodeID] = nodeInfo
	if chainID != "" {
		rm.chainIdToPeerId[chainID] = nodeID
	}

	rm.logger.Info("Bootnode registered",
		zap.String("nodeId", nodeID),
		zap.String("chainId", chainID),
		zap.String("ip", ip),
		zap.Int("port", port))

	return nil
}

// GetBootnodes returns all registered bootnodes
func (rm *RegistryManager) GetBootnodes() ([]*NodeInfo, error) {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	bootnodes := make([]*NodeInfo, 0)
	for _, node := range rm.nodes {
		if node.IsBootnode {
			bootnodes = append(bootnodes, node)
		}
	}

	return bootnodes, nil
}

// GetBootnodeByChainID returns a bootnode by chain ID
func (rm *RegistryManager) GetBootnodeByChainID(chainID string) (*NodeInfo, error) {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	devID := rm.chainIdToPeerId[chainID]
	if devID == "" {
		return nil, fmt.Errorf("bootnode not found for chain ID: %s", chainID)
	}

	node, ok := rm.nodes[devID]
	if !ok || !node.IsBootnode {
		return nil, fmt.Errorf("bootnode not found for chain ID: %s", chainID)
	}

	return node, nil
}
