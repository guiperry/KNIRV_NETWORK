# KNIRVGRAPH - Decentralized Knowledge Graph with Database Transactions

A comprehensive graph-based application featuring Network Resolution Vectors (NRV), Proof-of-Solution consensus, NRN token economics, and seamless integration with the KNIRV ecosystem. Operations are executed as atomic database transactions with full audit trails.

## Architecture

```
┌─────────────────────────────────────────────────────────────┐
│                    KNIRVGRAPH Layer                         │
│  ┌─────────────┐ ┌─────────────┐ ┌─────────────────────┐    │
│  │ NRV System  │ │ ErrorNodes  │ │   SkillNodes        │    │
│  └─────────────┘ └─────────────┘ └─────────────────────┘    │
│  ┌─────────────┐ ┌─────────────┐ ┌─────────────────────┐    │
│  │ Economics   │ │ Proof-of-   │ │   Graph Explorer    │    │
│  │ Integration │ │ Solution    │ │   (React)           │    │
│  └─────────────┘ └─────────────┘ └─────────────────────┘    │
└─────────────────────────────────────────────────────────────┘
                              │
                              │ HTTP/REST API + Database Transactions
                              │
┌─────────────────────────────────────────────────────────────┐
│                    Backend (Go)                             │
│  ┌─────────────┐ ┌─────────────┐ ┌─────────────────────┐    │
│  │ RPC Server  │ │ GraphChain  │ │    NRV System       │    │
│  │ +Economics  │ │    Core     │ │   (Vectors)         │    │
│  └─────────────┘ └─────────────┘ └─────────────────────┘    │
│  ┌─────────────┐ ┌─────────────┐ ┌─────────────────────┐    │
│  │   Storage   │ │ Operation   │ │   KNIRVORACLE       │    │
│  │  (BluntDB)  │ │   Log       │ │   Integration       │    │
│  └─────────────┘ └─────────────┘ └─────────────────────┘    │
└─────────────────────────────────────────────────────────────┘
```

## Deployment: single instance

KNIRVGRAPH is single-instance: run one instance per store. Test-suite and NRV-index
writes are ordered by an in-process mutex only, not by a store-level
compare-and-swap, so that mutex is the only guard. A store-level CAS is needed only
if KNIRVGRAPH is ever scaled out to multiple writers.

## Features

### 🧠 Network Resolution Vector (NRV) System
- **Vector Management**: Create, resolve, and maintain NetworkResolutionVectors
- **ErrorNodes**: Specialized nodes for tracking and resolving network errors
- **SkillNodes**: Capability-based nodes for AI agent skills and solutions
- **Confidence Scoring**: Cryptographic confidence verification for resolutions
- **Signature Verification**: Secure validation of vector authenticity

### 💰 Economics Integration
- **NRN Token Integration**: Seamless integration with KNIRVORACLE for NRN operations
- **Skill Confirmation**: Skill validation for KNIRVCHAIN commitment
- **Proof-of-Solution**: Reward distribution based on solution quality and efficiency
- **Economic Metrics**: Real-time tracking of network economic activity
- **Reward Distribution**: Automated NRN rewards for network participation

### 🔍 GraphRAG Integration (Retrieval-Augmented Generation)
- **Text Processing Pipeline**: Recursive, token-based, and semantic chunking with configurable overlap
- **Entity Extraction**: Regex-based and LLM-powered entity recognition with confidence scoring
- **Relationship Extraction**: Co-occurrence, pattern matching, and LLM-based relationship detection
- **Embedding Providers**: Deterministic, Ollama, custom text-embedder, and stub providers with caching
- **Vector Indexing**: HNSW-based ANN index for efficient similarity search
- **Hybrid Retrieval**: Combined vector + BM25 keyword search with weighted fusion
- **LightRAG & HippoRAG**: Graph-enhanced and adaptive retrieval strategies
- **Cross-Encoder Reranking**: LLM-powered relevance reranking for improved result quality
- **LLM Synthesis**: Answer generation with reasoning traces and source attribution
- **Document Lifecycle**: Incremental indexing, status tracking, and deletion via REST API
- **Primary Embedding Provider**: Custom text-embedder from https://github.com/guiperry/text-embedder

## 🧪 Testing Infrastructure

### Testing Architecture
KNIRVGRAPH implements comprehensive testing for both backend (Go) and frontend (React) components:

#### Frontend Testing (React + TypeScript)
```bash
# Run frontend tests
npm test

# Run tests with coverage
npm run test:coverage

# Run tests in watch mode
npm run test:watch

# Lint code
npm run lint
```

#### Backend Testing (Go)
```bash
# Run Go backend tests
go test -v ./...

# Run specific test packages
go test -v ./internal/...
go test -v ./pkg/...
go test -v ./cmd/...
```

#### Integration with Network Tests
```bash
# From project root - run KNIRVGRAPH network integration tests
cd integration-tests && go test -v -run TestKNIRVGRAPH

# Run comprehensive KNIRVGRAPH test suite
make test-graph

# Run KNIRVGRAPH comprehensive tests
cd KNIRVGRAPH && ./scripts/run-comprehensive-tests.sh
```

#### Test Structure
```
src/
├── __tests__/          # Frontend unit tests
│   └── App.test.tsx
├── test/              # Test utilities and setup
│   └── setup.ts
└── components/        # Component tests alongside source

backend/
├── internal/          # Go backend tests
├── pkg/              # Package tests
└── cmd/              # Command tests
```

### 🔗 KNIRV Ecosystem Integration
- **KNIRVORACLE Connectivity**: Direct integration with KNIRV blockchain
- **Cross-Component Communication**: Seamless interaction with other KNIRV services
- **Unified Authentication**: Shared authentication across KNIRV ecosystem
- **Real-time Synchronization**: Live updates and state synchronization

### 🏗️ Backend (Go)
- **Graph Consensus**: Byzantine fault-tolerant consensus adapted for graph structures
- **KNIRVBASE Storage**: High-performance graph data persistence with NRV support
- **REST API**: Complete graph data access with economics endpoints
- **P2P Networking**: Distributed node communication
- **CLI Tools**: Command-line interface for graph and NRV interaction
- **Graph Operations**: Node creation, edge management, path finding
- **Multi-dimensional Relationships**: Complex node interconnections with NRV vectors

### 🎨 Frontend (React)
- **Real-time Dashboard**: Live graph and economics statistics
- **NRV Explorer**: Browse and manage Network Resolution Vectors
- **ErrorNode Management**: Track and resolve network errors
- **SkillNode Registry**: Manage AI capabilities and skills
- **Economics Dashboard**: Monitor NRN token flows and rewards
- **Graph Visualization**: Interactive graph structure display with NRV overlays
- **Dark Theme**: Modern UI inspired by ai.google.dev
- **Responsive Design**: Mobile-friendly interface

## Quick Start

### Prerequisites
- Go 1.21+
- Node.js 18+
- npm or yarn
- KNIRVORACLE running (for economics integration)

### Development Setup

1. **Clone and setup backend**
   ```bash
   # Install Go dependencies
   cd KNIRVGRAPH
   go mod tidy

   # Build KNIRVGRAPH node
   go build -o bin/knirvgraph ./cmd/node/main.go
   ```

2. **Setup frontend**
   ```bash
   # Install frontend dependencies
   npm install
   ```

3. **Start KNIRVGRAPH with Economics Integration**
   ```bash
   # From project root - starts KNIRVGRAPH with full economics integration
   ./scripts/start-knirvgraph-with-economics.sh
   ```

4. **Alternative: Manual startup**
   ```bash
   # Terminal 1: Start KNIRVGRAPH node
   cd KNIRVGRAPH
   ./bin/knirvgraph --home ~/.knirvgraph --port 8081

   # Terminal 2: Start frontend dev server
   npm run dev
   ```

5. **Access the application**
   - Frontend: http://localhost:5173
   - Backend API: http://localhost:8081
   - Economics Endpoints: http://localhost:8081/economics/
   - NRV System: http://localhost:8081/nrv/

### Using the CLI

```bash
# Build CLI tool
make build

# Get GraphChain height
./build/graphchain-cli height

# Get node information
./build/graphchain-cli node genesis

# Get edge information
./build/graphchain-cli edge edge123

# Get graph heads
./build/graphchain-cli heads

# Get node neighbors
./build/graphchain-cli neighbors node1

# Find path between nodes
./build/graphchain-cli path node1 node2

# Create a new node
./build/graphchain-cli create-node --id node1 --parents genesis --weight 0.8

# Create a new edge
./build/graphchain-cli create-edge --from node1 --to node2 --weight 0.5

# Get account balance
./build/graphchain-cli account 0x1234567890123456789012345678901234567890

# Send graph transaction
./build/graphchain-cli send-tx \
  --from 0x1234567890123456789012345678901234567890 \
  --to 0x0987654321098765432109876543210987654321 \
  --amount 100 \
  --fee 1 \
  --type 5
```

## API Endpoints

### Graph REST API

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/height` | Get current GraphChain height |
| GET | `/node/{nodeID}` | Get node by ID |
| GET | `/edge/{edgeID}` | Get edge by ID |
| GET | `/graph/heads` | Get current graph heads |
| GET | `/graph/neighbors/{nodeID}` | Get node neighbors |
| GET | `/graph/path/{from}/{to}` | Find path between nodes |
| POST | `/graph/traverse` | Execute graph traversal query |
| GET | `/account/{address}` | Get account information |
| POST | `/transaction` | Submit new graph transaction |
| POST | `/node` | Create new graph node |
| POST | `/edge` | Create new graph edge |

### NRV System API

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/nrv/vectors` | Get all NRV vectors |
| POST | `/nrv/vectors` | Create new NRV vector |
| GET | `/nrv/vectors/resolve/{targetHash}` | Resolve target hash to vectors |
| GET | `/nrv/errors` | Get all error nodes |
| POST | `/nrv/errors` | Create new error node |
| GET | `/nrv/skills` | Get all skill nodes |
| POST | `/nrv/skills` | Create new skill node |
| GET | `/nrv/skills/for-error/{errorType}` | Get skills for specific error type |

### Economics API

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/economics/metrics` | Get economic metrics and statistics |
| POST | `/economics/skill/confirm` | Confirm skill for KNIRVCHAIN commitment |
| POST | `/economics/rewards/distribute` | Distribute NRN rewards |
| POST | `/economics/proof/solution` | Submit proof of solution for rewards |

### System API

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/health` | System health check with service status |

### GraphRAG Processing API

| Method | Endpoint | Description |
|--------|----------|-------------|
| POST | `/api/v1/document` | Ingest and index a document |
| DELETE | `/api/v1/document/{id}` | Delete an indexed document |
| GET | `/api/v1/index/{id}/status` | Get document indexing status |
| GET/POST | `/api/v1/query` | Retrieve and synthesize answers from indexed documents |

### Example API Usage

#### Graph Operations
```bash
# Get current height
curl http://localhost:8081/height

# Get node
curl http://localhost:8081/node/genesis

# Get graph heads
curl http://localhost:8081/graph/heads

# Find path between nodes
curl http://localhost:8081/graph/path/node1/node2

# Create node
curl -X POST http://localhost:8081/node \
  -H "Content-Type: application/json" \
  -d '{
    "id": "node1",
    "parents": ["genesis"],
    "weight": 0.8,
    "data": {
      "transactions": [],
      "state_changes": [],
      "edges": []
    }
  }'
```

#### NRV System Operations
```bash
# Create an error node
curl -X POST http://localhost:8081/nrv/errors \
  -H "Content-Type: application/json" \
  -d '{
    "error_type": "network_timeout",
    "description": "Connection timeout to external service",
    "context": {
      "service": "api.example.com",
      "timeout": 30000,
      "retry_count": 3
    },
    "severity": 2
  }'

# Create a skill node
curl -X POST http://localhost:8081/nrv/skills \
  -H "Content-Type: application/json" \
  -d '{
    "skill_type": "network_diagnostics",
    "capabilities": ["ping_test", "traceroute", "dns_lookup"],
    "requirements": {
      "min_confidence": 0.8,
      "network_access": true
    }
  }'

# Create NRV vector
curl -X POST http://localhost:8081/nrv/vectors \
  -H "Content-Type: application/json" \
  -d '{
    "target_hash": "abc123def456",
    "coordinates": [0.1, 0.2, 0.3, 0.4, 0.5],
    "metadata": {
      "error_type": "network_timeout",
      "skill_type": "network_diagnostics"
    }
  }'

# Get all error nodes
curl http://localhost:8081/nrv/errors

# Get skills for specific error type
curl http://localhost:8081/nrv/skills/for-error/network_timeout
```

#### Economics Operations
```bash
# Get economic metrics
curl http://localhost:8081/economics/metrics

# Confirm a skill for KNIRVCHAIN commitment
curl -X POST http://localhost:8081/economics/skill/confirm \
  -H "Content-Type: application/json" \
  -d '{
    "skill_id": "skill456",
    "nrv_id": "nrv789",
    "creator_id": "creator123"
  }'

# Distribute rewards
curl -X POST http://localhost:8081/economics/rewards/distribute \
  -H "Content-Type: application/json" \
  -d '{
    "recipient_id": "solver123",
    "amount": "500000",
    "reason": "successful_error_resolution"
  }'

# Submit solution proof
curl -X POST http://localhost:8081/economics/proof/solution \
  -H "Content-Type: application/json" \
  -d '{
    "error_node_id": "error123",
    "skill_node_id": "skill456",
    "solver_id": "solver789",
    "efficiency_score": 0.95,
    "quality_score": 0.88
  }'
```

#### System Health
```bash
# Check system health
curl http://localhost:8081/health
```

#### GraphRAG Operations
```bash
# Ingest a document
curl -X POST http://localhost:8081/api/v1/document \
  -H "Content-Type: application/json" \
  -d '{
    "document": {
      "id": "doc1",
      "source_id": "source1",
      "content": "KNIRVGRAPH is a decentralized knowledge graph...",
      "metadata": {"author": "knirv", "version": "1.0"}
    },
    "overwrite": false
  }'

# Query the index
curl -X POST http://localhost:8081/api/v1/query \
  -H "Content-Type: application/json" \
  -d '{
    "query": "What is KNIRVGRAPH?",
    "top_k": 5,
    "use_hybrid": true,
    "use_rerank": true,
    "synthesize": true
  }'

# Get document status
curl http://localhost:8081/api/v1/index/doc1/status

# Delete a document
curl -X DELETE http://localhost:8081/api/v1/document/doc1
```

## Testing Economics Integration

### Automated Testing
```bash
# Run comprehensive economics integration tests
./scripts/test-knirvgraph-economics.sh

# This will test:
# - KNIRVGRAPH connectivity
# - KNIRVORACLE integration
# - NRV system operations
# - Economics endpoints
# - Skill confirmation for KNIRVCHAIN commitment
# - Reward distribution
# - Proof-of-Solution mechanism
```

### Manual Testing Workflow
```bash
# 1. Start KNIRVGRAPH with economics
./scripts/start-knirvgraph-with-economics.sh

# 2. In another terminal, test the integration
./scripts/test-knirvgraph-economics.sh

# 3. Monitor logs
tail -f KNIRVGRAPH/logs/knirvgraph.log
```

### Environment Configuration
```bash
# Set KNIRVORACLE URL (default: http://localhost:1317)
export KNIRVORACLE_URL=http://localhost:1317

# Set KNIRVGRAPH port (default: 8081)
export KNIRVGRAPH_PORT=8081

# Enable/disable economics (default: true)
export ECONOMICS_ENABLED=true
```

## Project Structure

```
KNIRVGRAPH/
├── cmd/                    # Command-line applications
│   ├── node/              # KNIRVGRAPH node with NRV and economics
│   └── cli/               # CLI tool for graph operations
├── internal/              # Private application code
│   ├── app/               # Application logic with economics integration
│   ├── graphchain/        # GraphChain core
│   ├── nrv/               # Network Resolution Vector system
│   ├── economics/         # NRN token integration and Proof-of-Solution
│   ├── network/           # Networking and RPC with economics endpoints
│   ├── storage/           # Data persistence with NRV support
│   ├── types/             # Data structures for graph and NRV
│   ├── processing/        # Text chunking and entity/relationship extraction
│   ├── embeddings/        # Embedding providers (deterministic, Ollama, text-embedder)
│   ├── vector/            # Vector index (HNSW-based ANN search)
│   ├── retrieval/         # BM25, hybrid retrieval, LightRAG, HippoRAG, reranking
│   ├── synthesis/         # LLM-powered answer synthesis
│   ├── query/             # Query processor orchestrating retrieval + synthesis
│   └── indexing/          # Document lifecycle and index management
├── pkg/                   # Public libraries
│   ├── crypto/            # Cryptographic functions
│   └── utils/             # Utility functions
├── config/                # Configuration files
├── docs/                  # Documentation
│   └── NRV_SYSTEM.md     # NRV system documentation
├── src/                   # React frontend
│   ├── components/        # React components with NRV and economics
│   ├── pages/             # Page components
│   ├── services/          # API services for graph, NRV, and economics
│   └── context/           # React context
├── public/                # Static assets
├── bin/                   # Built binaries
├── logs/                  # Application logs
├── go.mod                 # Go module definition
├── package.json           # Node.js dependencies
├── Makefile              # Build automation
└── README.md             # This file
```

## Development

### Backend Development

```bash
# Run tests
make test

# Format code
make fmt

# Lint code
make lint

# Build binaries
make build

# Clean build artifacts
make clean
```

### Frontend Development

```bash
# Start development server
npm run dev

# Build for production
npm run build

# Run linting
npm run lint
```

### Full Stack Development

```bash
# Start both backend and frontend
make dev
```

### Graph Testing

```bash
# Create genesis graph
make create-genesis-graph

# Test graph operations
make test-graph
```

## Configuration

### Backend Configuration

Edit `config/default.toml`:

```toml
[network]
listen_address = "tcp://0.0.0.0:26656"
seeds = []
max_peers = 50

[consensus]
timeout_propose = 3000
timeout_propose_delta = 500
timeout_prevote = 1000
timeout_precommit = 1000

[storage]
db_path = "./data/graphchain.db"

[rpc]
listen_address = "tcp://0.0.0.0:26657"
port = 8080

[graph]
max_nodes_per_level = 1000
max_edges_per_node = 100
allow_cycles = false
consensus_threshold = 0.67
traversal_depth_limit = 50
max_heads = 10
weight_decay_factor = 0.95

[bluntdb]
db_path = "./data/graphchain.db"
sync_writes = true
value_log_max_entries = 1000000
gc_interval = 300
backup_interval = 3600
```

### Frontend Configuration

The frontend automatically connects to the backend API at `http://localhost:8080`. To change this, update `src/services/api.ts`.

## Testing

### Backend Tests
```bash
make test
```

### DRQ validation service integration

`internal/app/drq_loop_integration_test.go` runs the production DRQ validation client
against the REAL backend validation routes. The test builds
`backend_server/cmd/validation_contract_server` from the KNIRV_CORP module and starts it
as a separate process listening on a unix socket. It mints HS256 service tokens with the
shared test secret and drives `newValidationServiceClient`, `SubmitClusterForValidation`
and `GetValidationProof` over that socket. It asserts the real behaviour:

- a correctly signed scoped token can create a task (201, status `pending`);
- the owner-tenant proof read returns no proof yet (the backend reports `pending`, result `null`);
- a different-tenant token is refused with 403;
- an unsigned token and a token signed with another key are refused with 401;
- the scoped token cannot reach `/execute` (401).

A valid proof needs the execute route and an inference run, so the test does not claim one.

The backend module must be present at `../../../KNIRV_CORP/packages/server/full_source/backend_server`,
or be named with `KNIRV_BACKEND_SERVER_DIR`. The test fails (it does not skip) if it is absent.
Run it with a Go 1.25.7 toolchain (`GOTOOLCHAIN=go1.25.7`).

### Frontend Tests
```bash
npm test
```

### Graph Operations Tests
```bash
# Test node creation
./build/graphchain-cli create-node --id test1 --weight 1.0

# Test edge creation
./build/graphchain-cli create-edge --from test1 --to genesis --weight 0.5

# Test path finding
./build/graphchain-cli path test1 genesis
```

## Production Deployment

1. **Build production assets**
   ```bash
   make prod
   ```

2. **Deploy backend**
   ```bash
   # Copy binary to server
   scp build/graphchain-node user@server:/usr/local/bin/
   
   # Start service
   graphchain-node -home /var/lib/graphchain -rpc-port 8080
   ```

3. **Deploy frontend**
   ```bash
   # Build and deploy static files
   npm run build
   # Deploy dist/ folder to web server
   ```

## Graph Features

### Node Operations
- **Create Nodes**: Add new nodes with parent relationships
- **Update Nodes**: Modify node properties and relationships
- **Delete Nodes**: Remove nodes and update graph structure
- **Query Nodes**: Retrieve node information and metadata

### Edge Operations
- **Create Edges**: Establish weighted connections between nodes
- **Update Edges**: Modify edge weights and properties
- **Delete Edges**: Remove connections while maintaining graph integrity
- **Query Edges**: Retrieve edge information and traversal data

### Graph Traversal
- **Path Finding**: Discover routes between any two nodes
- **Neighbor Discovery**: Find all connected nodes
- **Subgraph Extraction**: Extract portions of the graph
- **Cycle Detection**: Identify and prevent circular dependencies

### Consensus Features
- **Graph Validation**: Ensure graph structure integrity
- **Multi-dimensional Consensus**: Consensus across graph topology
- **Weight-based Validation**: Consensus based on node and edge weights
- **Byzantine Fault Tolerance**: Maintain consistency despite failures

## Contributing

1. Fork the repository
2. Create a feature branch
3. Make your changes
4. Add tests
5. Submit a pull request

## License

MIT License - see LICENSE file for details.

## Support

- Open issues on GitHub
- Check the documentation
- Contact the development team

## Roadmap

### ✅ Completed (August 2025)
- [x] **NRV System Implementation** - Complete Network Resolution Vector system
- [x] **Economics Integration** - Full NRN token integration with KNIRVORACLE
- [x] **Proof-of-Solution** - Reward mechanism for error resolution
- [x] **ErrorNodes & SkillNodes** - Specialized node types for AI capabilities
- [x] **KNIRV Ecosystem Integration** - Seamless integration with other KNIRV components
- [x] **Economic Metrics Tracking** - Real-time economics monitoring
- [x] **Automated Testing** - Comprehensive test suite for economics integration
- [x] **GraphRAG Migration** - Text processing, embedding, vector indexing, retrieval, and synthesis migrated into KNIRVGRAPH

### 🔄 In Progress
- [ ] **Enhanced Graph Visualization** - NRV-aware graph visualization tools
- [ ] **Advanced NRV Algorithms** - Improved vector resolution and confidence scoring
- [ ] **Cross-Component DHT** - Enhanced DHT integration with other KNIRV services
- [ ] **Real Embedding Provider Integration** - Connect custom text-embedder and Ollama in production
- [ ] **Advanced Retrieval Strategies** - LightRAG graph-enhanced retrieval tuning

### 📋 Planned
- [ ] **Graph Smart Contracts** - Smart contract layer for graph operations
- [ ] **Enhanced Graph Consensus** - Multi-dimensional consensus mechanisms
- [ ] **Cross-Graph Bridges** - Inter-graph communication protocols
- [ ] **Advanced Graph Algorithms** - Machine learning-enhanced graph operations
- [ ] **Mobile Applications** - Mobile interface for KNIRVGRAPH
- [ ] **Graph Analytics Dashboard** - Advanced analytics and insights
- [ ] **Multi-Language Support** - SDK support for multiple programming languages
- [ ] **Real-time Collaboration** - Multi-user graph editing and collaboration
- [ ] **Graph Machine Learning** - AI-powered graph analysis and prediction