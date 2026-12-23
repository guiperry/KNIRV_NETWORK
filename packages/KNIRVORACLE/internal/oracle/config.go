package oracle

import (
	"fmt"
	"math/big"
	"os"
	"strconv"
	"strings"
	"time"
)

// starterAllowanceWholeNRN is the developer starter allowance in whole NRN (P-14).
const starterAllowanceWholeNRN = 5

// nrnDecimals is the NRN token's decimals. It MUST equal token.NRN.Decimals() (nrn.go
// sets 18); starter_scale_test.go pins that, so a change on either side fails a test.
const nrnDecimals = 18

// nrnBaseUnits converts whole NRN to base units: whole x 10^nrnDecimals.
func nrnBaseUnits(whole int64) *big.Int {
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(nrnDecimals), nil)
	return new(big.Int).Mul(big.NewInt(whole), scale)
}

// isProductionNetworkMode mirrors KNIRVGATEWAY's mode resolution: an explicit
// KNIRV_NETWORK_MODE wins; otherwise the legacy KNIRV_TESTNET=true|1|yes
// selects testnet; and an unset mode selects production. The Oracle's ChainID
// (knirvoracle-1) remains distinct from its mode-specific NetworkID.
func isProductionNetworkMode() bool {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("KNIRV_NETWORK_MODE")))
	if mode != "" {
		return mode == "production" || mode == "prod" || mode == "mainnet"
	}
	// Exact match, same as KNIRVGATEWAY getEnvBool: "TRUE" or " true " is not testnet.
	testnet := os.Getenv("KNIRV_TESTNET")
	return testnet != "true" && testnet != "1" && testnet != "yes"
}

// LoadConfigFromEnv loads Oracle configuration from environment variables
// Falls back to defaults if variables are not set
func LoadConfigFromEnv() (*OracleConfig, error) {
	config := DefaultOracleConfig()
	// P-14: developers get 5 NRN. The default is 5 x 10^decimals base units, computed
	// from the token's decimals (Q505: nrn.go's 18 decimals are the scale every
	// settlement path uses), unless the env overrides it.
	config.StarterAllowanceBaseUnits = nrnBaseUnits(starterAllowanceWholeNRN)
	if isProductionNetworkMode() {
		config.NetworkID = "knirv-mainnet"
	}

	// Core Oracle Settings
	if chainID := os.Getenv("ORACLE_CHAIN_ID"); chainID != "" {
		config.ChainID = chainID
	}

	if networkID := os.Getenv("ORACLE_NETWORK_ID"); networkID != "" {
		config.NetworkID = networkID
	}

	if blockTimeStr := os.Getenv("ORACLE_BLOCK_TIME"); blockTimeStr != "" {
		blockTime, err := strconv.Atoi(blockTimeStr)
		if err != nil {
			return nil, fmt.Errorf("invalid ORACLE_BLOCK_TIME: %w", err)
		}
		config.BlockTime = time.Duration(blockTime) * time.Second
	} else {
		// No explicit override: derive the heartbeat cadence from network
		// mode. Owner decision 2026-11-28 00:11 ET (Q332): heartbeat OFF
		// (BlockTime=0) IS the intended production behaviour for a production
		// node with no mode variable set. The heartbeat is held off on purpose
		// pending liveness verification at zero heartbeat. Operators who need a
		// periodic heartbeat must set ORACLE_BLOCK_TIME explicitly (seconds);
		// real checkpoint, finality, and rollup submissions already commit
		// immediately regardless (see Oracle.commitAuditMMR). The checkpoint
		// dispute window is wall-clock based (registry.DefaultProofWindow and
		// CheckpointRecord.FinalBy), not block-height based.
		if isProductionNetworkMode() {
			config.BlockTime = 0
		} else {
			config.BlockTime = 30 * time.Minute
		}
	}

	// Token Configuration
	if initialSupplyStr := os.Getenv("ORACLE_INITIAL_SUPPLY"); initialSupplyStr != "" {
		initialSupply, ok := new(big.Int).SetString(initialSupplyStr, 10)
		if !ok {
			return nil, fmt.Errorf("invalid ORACLE_INITIAL_SUPPLY: %s", initialSupplyStr)
		}
		config.InitialSupply = initialSupply
	}

	if maxSupplyStr := os.Getenv("ORACLE_MAX_SUPPLY"); maxSupplyStr != "" {
		maxSupply, ok := new(big.Int).SetString(maxSupplyStr, 10)
		if !ok {
			return nil, fmt.Errorf("invalid ORACLE_MAX_SUPPLY: %s", maxSupplyStr)
		}
		config.MaxSupply = maxSupply
	}

	if ownerKey := os.Getenv("ORACLE_OWNER_KEY"); ownerKey != "" {
		config.OwnerPrivateKey = ownerKey
	}

	if chainVerifyURL := os.Getenv("ORACLE_CHAIN_VERIFY_URL"); chainVerifyURL != "" {
		config.ChainVerifyURL = chainVerifyURL
	}

	if contractAddr := os.Getenv("ORACLE_NRN_CONTRACT"); contractAddr != "" {
		config.ContractAddress = contractAddr
	}

	if xionRPC := os.Getenv("ORACLE_XION_RPC"); xionRPC != "" {
		config.XionRPC = xionRPC
	}

	// P2P Configuration
	if p2pAddr := os.Getenv("ORACLE_P2P_ADDR"); p2pAddr != "" {
		config.P2PListenAddr = p2pAddr
	}

	if bootstrapPeers := os.Getenv("ORACLE_BOOTSTRAP_PEERS"); bootstrapPeers != "" {
		config.BootstrapPeers = strings.Split(bootstrapPeers, ",")
	}

	if dhtEnabledStr := os.Getenv("ORACLE_DHT_ENABLED"); dhtEnabledStr != "" {
		dhtEnabled, err := strconv.ParseBool(dhtEnabledStr)
		if err != nil {
			return nil, fmt.Errorf("invalid ORACLE_DHT_ENABLED: %w", err)
		}
		config.DHTEnabled = dhtEnabled
	}

	if gossipEnabledStr := os.Getenv("ORACLE_GOSSIPSUB_ENABLED"); gossipEnabledStr != "" {
		gossipEnabled, err := strconv.ParseBool(gossipEnabledStr)
		if err != nil {
			return nil, fmt.Errorf("invalid ORACLE_GOSSIPSUB_ENABLED: %w", err)
		}
		config.GossipSubEnabled = gossipEnabled
	}

	// RPC & API
	if rpcAddr := os.Getenv("ORACLE_RPC_ADDR"); rpcAddr != "" {
		config.RPCAddr = rpcAddr
	}

	if apiAddr := os.Getenv("ORACLE_API_ADDR"); apiAddr != "" {
		config.APIAddr = apiAddr
	}

	if walletServerEnabledStr := os.Getenv("ORACLE_WALLET_SERVER_ENABLED"); walletServerEnabledStr != "" {
		walletServerEnabled, err := strconv.ParseBool(walletServerEnabledStr)
		if err != nil {
			return nil, fmt.Errorf("invalid ORACLE_WALLET_SERVER_ENABLED: %w", err)
		}
		config.WalletServerEnabled = walletServerEnabled
	}

	if walletInitialFundStr := os.Getenv("ORACLE_WALLET_INITIAL_FUNDING"); walletInitialFundStr != "" {
		walletInitialFund, ok := new(big.Int).SetString(walletInitialFundStr, 10)
		if !ok {
			return nil, fmt.Errorf("invalid ORACLE_WALLET_INITIAL_FUNDING: %s", walletInitialFundStr)
		}
		config.WalletInitialFund = walletInitialFund
	}

	// IBC Configuration
	if ibcEnabledStr := os.Getenv("ORACLE_IBC_ENABLED"); ibcEnabledStr != "" {
		ibcEnabled, err := strconv.ParseBool(ibcEnabledStr)
		if err != nil {
			return nil, fmt.Errorf("invalid ORACLE_IBC_ENABLED: %w", err)
		}
		config.IBCEnabled = ibcEnabled
	}

	// Storage
	if dataDir := os.Getenv("ORACLE_DATA_DIR"); dataDir != "" {
		config.DataDir = dataDir
	}

	if dbBackend := os.Getenv("ORACLE_DB_BACKEND"); dbBackend != "" {
		config.DBBackend = dbBackend
	}

	// Validator Mode
	if validatorModeStr := os.Getenv("ORACLE_VALIDATOR_MODE"); validatorModeStr != "" {
		validatorMode, err := strconv.ParseBool(validatorModeStr)
		if err != nil {
			return nil, fmt.Errorf("invalid ORACLE_VALIDATOR_MODE: %w", err)
		}
		config.ValidatorMode = validatorMode
	}

	// Activation mode, rendered by KNIRVSERVER from noderole.Resolve.
	if modeRaw := os.Getenv("ORACLE_MODE"); modeRaw != "" {
		mode, err := NormalizeMode(modeRaw)
		if err != nil {
			return nil, err
		}
		config.Mode = mode
	}

	// Standby replication configuration. The source list is intentionally
	// separate from bootstrap peers: replication is authenticated HTTP through
	// the gateway proxy, not Oracle P2P gossip.
	if sources := os.Getenv("ORACLE_REPLICATION_SOURCES"); sources != "" {
		config.ReplicationSources = splitNonEmpty(sources)
	}
	if anchor := os.Getenv("ORACLE_REPLICATION_TRUST_ANCHOR"); anchor != "" {
		config.ReplicationTrustAnchor = anchor
	}
	if seconds := os.Getenv("ORACLE_REPLICATION_INTERVAL"); seconds != "" {
		value, err := strconv.Atoi(seconds)
		if err != nil || value <= 0 {
			return nil, fmt.Errorf("invalid ORACLE_REPLICATION_INTERVAL: %q", seconds)
		}
		config.ReplicationInterval = time.Duration(value) * time.Second
	}

	// Payment processor (fiat-triggered NRN disbursement)
	if v := os.Getenv("ORACLE_PAYMENT_PROCESSOR_ENABLED"); v != "" {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid ORACLE_PAYMENT_PROCESSOR_ENABLED: %w", err)
		}
		config.PaymentProcessorEnabled = enabled
	}
	if v := os.Getenv("STRIPE_SECRET_KEY"); v != "" {
		config.StripeSecretKey = v
	}
	if v := os.Getenv("STRIPE_WEBHOOK_SECRET"); v != "" {
		config.StripeWebhookSecret = v
	}
	if v := os.Getenv("STRIPE_THIN_WEBHOOK_SECRET"); v != "" {
		config.StripeThinWebhookSecret = v
	}
	if v := os.Getenv("COINBASE_API_KEY"); v != "" {
		config.CoinbaseAPIKey = v
	}
	if v := os.Getenv("COINBASE_WEBHOOK_SECRET"); v != "" {
		config.CoinbaseWebhookSecret = v
	}
	if v := os.Getenv("ORACLE_PAYMENT_TOKEN_DECIMALS"); v != "" {
		decimals, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("invalid ORACLE_PAYMENT_TOKEN_DECIMALS: %w", err)
		}
		config.PaymentTokenDecimals = decimals
	}
	if v := os.Getenv("ORACLE_STARTER_ALLOWANCE_BASE_UNITS"); v != "" {
		amount, ok := new(big.Int).SetString(v, 10)
		if !ok || amount.Sign() <= 0 {
			return nil, fmt.Errorf("invalid ORACLE_STARTER_ALLOWANCE_BASE_UNITS: want a positive integer in base units")
		}
		config.StarterAllowanceBaseUnits = amount
	}
	if v := os.Getenv("ORACLE_MIN_STAKE_NRN"); v != "" {
		whole, err := strconv.ParseUint(v, 10, 64)
		if err != nil || whole == 0 {
			return nil, fmt.Errorf("invalid ORACLE_MIN_STAKE_NRN: want a positive whole number of NRN")
		}
		config.MinStakeNRN = whole
	}
	if v := os.Getenv("ORACLE_MIN_VALIDATOR_STAKE_NRN"); v != "" {
		whole, err := strconv.ParseUint(v, 10, 64)
		if err != nil || whole == 0 {
			return nil, fmt.Errorf("invalid ORACLE_MIN_VALIDATOR_STAKE_NRN: want a positive whole number of NRN")
		}
		config.MinValidatorStakeNRN = whole
	}
	if v := os.Getenv("ORACLE_PROPOSAL_DEPOSIT_NRN"); v != "" {
		whole, err := strconv.ParseUint(v, 10, 64)
		if err != nil || whole == 0 {
			return nil, fmt.Errorf("invalid ORACLE_PROPOSAL_DEPOSIT_NRN: want a positive whole number of NRN")
		}
		config.ProposalDepositNRN = whole
	}
	if v := os.Getenv("ORACLE_MAX_TRANSFER_NRN"); v != "" {
		whole, err := strconv.ParseUint(v, 10, 64)
		if err != nil || whole == 0 {
			return nil, fmt.Errorf("invalid ORACLE_MAX_TRANSFER_NRN: want a positive whole number of NRN")
		}
		config.MaxTransferNRN = whole
	}
	if v := os.Getenv("ORACLE_PAYMENT_USD_PER_TOKEN"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid ORACLE_PAYMENT_USD_PER_TOKEN: %w", err)
		}
		config.PaymentUSDPerToken = f
	}
	if v := os.Getenv("ORACLE_PAYMENT_ETH_PER_TOKEN"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid ORACLE_PAYMENT_ETH_PER_TOKEN: %w", err)
		}
		config.PaymentETHPerToken = f
	}
	if v := os.Getenv("ORACLE_STRIPE_PROFESSIONAL_PRICE_ID"); v != "" {
		config.StripeProfessionalPriceID = v
	}
	if v := os.Getenv("ORACLE_STRIPE_ENTERPRISE_PRICE_ID"); v != "" {
		config.StripeEnterprisePriceID = v
	}
	if v := os.Getenv("ORACLE_STRIPE_INVESTOR_PRICE_ID"); v != "" {
		config.StripeInvestorPriceID = v
	}
	if v := os.Getenv("ORACLE_PAYMENT_SUCCESS_URL"); v != "" {
		config.PaymentSuccessURL = v
	}
	if v := os.Getenv("ORACLE_PAYMENT_CANCEL_URL"); v != "" {
		config.PaymentCancelURL = v
	}
	if v := os.Getenv("ORACLE_PAYMENT_ONBOARDING_CALLBACK_URL"); v != "" {
		config.PaymentOnboardingCallbackURL = v
	}

	return config, nil
}

func splitNonEmpty(value string) []string {
	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			result = append(result, part)
		}
	}
	return result
}

// ValidateConfig validates the Oracle configuration
func ValidateConfig(config *OracleConfig) error {
	if config.ChainID == "" {
		return fmt.Errorf("chain_id is required")
	}

	if config.NetworkID == "" {
		return fmt.Errorf("network_id is required")
	}

	// 0 is a valid, deliberate value: it disables the periodic heartbeat
	// ticker entirely (see consensus/engine.go's consensusLoop), which is the
	// production/mainnet default — checkpoint/finality/rollup submissions
	// already commit immediately regardless. Only negative values are invalid.
	if config.BlockTime < 0 {
		return fmt.Errorf("block_time cannot be negative")
	}

	if config.InitialSupply == nil || config.InitialSupply.Cmp(big.NewInt(0)) <= 0 {
		return fmt.Errorf("initial_supply must be positive")
	}

	if config.MaxSupply == nil || config.MaxSupply.Cmp(big.NewInt(0)) <= 0 {
		return fmt.Errorf("max_supply must be positive")
	}

	if config.InitialSupply.Cmp(config.MaxSupply) > 0 {
		return fmt.Errorf("initial_supply cannot exceed max_supply")
	}

	if config.DataDir == "" {
		return fmt.Errorf("data_dir is required")
	}

	if config.DBBackend != "badger" && config.DBBackend != "memory" {
		return fmt.Errorf("db_backend must be 'badger' or 'memory'")
	}

	return nil
}

// ConfigSummary returns a human-readable summary of the configuration
// (without sensitive data like private keys)
func ConfigSummary(config *OracleConfig) string {
	walletInitialFund := "0"
	if config.WalletInitialFund != nil {
		walletInitialFund = config.WalletInitialFund.String()
	}

	return fmt.Sprintf(`Oracle Configuration:
  Chain ID: %s
  Network ID: %s
  Block Time: %v
  Initial Supply: %s NRN
  Max Supply: %s NRN
  P2P Listen: %s
  Bootstrap Peers: %d
  DHT Enabled: %t
  GossipSub Enabled: %t
  IBC Enabled: %t
  Data Directory: %s
  DB Backend: %s
  Validator Mode: %t
  RPC Address: %s
  API Address: %s
  Wallet Server Enabled: %t
  Wallet Initial Funding: %s`,
		config.ChainID,
		config.NetworkID,
		config.BlockTime,
		config.InitialSupply.String(),
		config.MaxSupply.String(),
		config.P2PListenAddr,
		len(config.BootstrapPeers),
		config.DHTEnabled,
		config.GossipSubEnabled,
		config.IBCEnabled,
		config.DataDir,
		config.DBBackend,
		config.ValidatorMode,
		config.RPCAddr,
		config.APIAddr,
		config.WalletServerEnabled,
		walletInitialFund,
	)
}

// HasRootKey reports whether the oracle owner private key is present.
// The oracle only runs when a root key is configured.
func HasRootKey(config *OracleConfig) bool {
	return config.OwnerPrivateKey != ""
}
