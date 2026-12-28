//! KNIRV's official asynchronous Rust SDK.
//!
//! The crate mirrors the Transaction, Gateway, unified-service, controller-wallet,
//! and canonical direct-signing APIs supplied by the Go and TypeScript SDKs.

pub mod actuarial;
pub mod authority;
pub mod bindings;
pub mod childkey;
pub mod client;
pub mod crypto;
pub mod error;
pub mod evidence;
#[cfg(feature = "mldsa")]
pub mod mldsa;
pub mod gateway;
pub mod governance;
pub mod http_transport;
pub mod frame;
pub mod models;
pub mod noderole;
pub mod oracled;
#[cfg(feature = "relay-e2e")]
pub mod relay_e2e;
pub mod replication;
#[cfg(feature = "secrets")]
pub mod secrets;
pub mod services;
pub mod signing;
pub mod transaction;
pub mod transmission;
pub mod types;
#[cfg(all(feature = "secrets", feature = "module-manifest"))]
pub mod unlock;
#[cfg(all(unix, feature = "secrets", feature = "module-manifest"))]
pub mod unlock_socket;
pub mod uri;
#[cfg(feature = "vault")]
pub mod vault;
pub mod wallet;
pub mod wallet_protocol;
#[cfg(feature = "module-manifest")]
pub mod wasm_modules;

pub use actuarial::ActuarialService;
pub use bindings::{
    call_json_async_with_transport, call_json_with_transport, call_local_json, is_network_operation, local_operation, BindingConfig, BindingEngine, BindingError, BindingErrorCode,
    RequestEnvelope, ResponseEnvelope, BINDING_API_VERSION,
};
pub use client::{ClientConfig, HttpClient, Network, NetworkInfo, RetryConfig};
pub use error::{Error, Result};
#[cfg(feature = "http-reqwest")]
pub use http_transport::ReqwestTransport;
pub use gateway::GatewayClient;
pub use http_transport::{decode_response, encode_request, HttpRequest, HttpResponse, HttpTransport, JsonTransport, TransportError, TransportErrorKind};
pub use governance::GovernanceClient;
pub use oracled::OracleClient;
pub use services::*;
pub use transaction::TransactionClient;
pub use transmission::*;
pub use types::{
    ActuarialRiskClass, ActuarialRiskClassLimits, ClaimSubmissionRequest,
    CreateActuarialRiskClassRequest, CreateStakeRequest, CreateSubmissionArtifactsRequest,
    CreateSubmissionRequest, ExposureSummary, PoolReport, RequestQuoteRequest,
    RequestStakeExitRequest, SignedActuarialIntent, StakePosition, SyndicatePool,
    VulnerabilitySubmission,
};
pub use uri::{derive_id, normalize_id, parse as parse_uri, Kind as UriKind, Result as UriResult};
pub use wallet::KnirvWallet;
#[cfg(feature = "module-manifest")]
pub use wasm_modules::{materialize_wasm_module, wasm_module, WasmModule, WasmModuleMetadata};

/// A unified client for all KNIRV HTTP services.
#[derive(Clone, Debug)]
pub struct KnirvClient {
    pub transaction: TransactionClient,
    pub gateway: GatewayClient,
    pub wallet: KnirvWallet,
    pub oracled: OracleClient,
    pub governance: GovernanceClient,
    pub crypto: crypto::CryptoService,
    pub badges: BadgeService,
    pub dve: DVEService,
    pub treasury: TreasuryService,
    pub agents: AgentService,
    /// KNIRVROUTER connectivity proofs, routes, and network statistics.
    pub network: NetworkService,
    pub factuality: FactualityService,
    pub health: HealthService,
    pub config: ConfigService,
    pub transmission: TransmissionClient,
    pub actuarial: ActuarialService,
    /// Static configuration for the selected KNIRV environment.
    pub network_info: NetworkInfo,
}

impl KnirvClient {
    /// Creates a client for a KNIRV environment. Custom service URLs override
    /// the selected network's defaults.
    pub fn new(config: ClientConfig) -> Result<Self> {
        let mut network = NetworkInfo::for_network(config.network);
        let transaction_url = config
            .transaction_url
            .clone()
            .unwrap_or_else(|| network.services.chain.clone());
        let gateway_url = config
            .gateway_url
            .clone()
            .unwrap_or_else(|| network.services.gateway.clone());
        let controller_url = config
            .controller_url
            .clone()
            .unwrap_or_else(|| network.services.controller.clone());
        let backend_url = config
            .backend_url
            .clone()
            .unwrap_or_else(|| network.services.backend.clone());
        network.services.chain = transaction_url.clone();
        network.services.gateway = gateway_url.clone();
        network.services.controller = controller_url.clone();
        network.services.backend = backend_url.clone();
        Ok(Self {
            transaction: TransactionClient::new(HttpClient::new(transaction_url, config.clone())?),
            gateway: GatewayClient::new(HttpClient::new(&gateway_url, config.clone())?),
            wallet: KnirvWallet::new(HttpClient::new(&controller_url, config.clone())?),
            oracled: OracleClient::new_with_http(HttpClient::new(
                &network.services.oracle,
                config.clone(),
            )?),
            governance: GovernanceClient::new_with_http(
                HttpClient::new(&network.services.oracle, config.clone())?,
                HttpClient::new(&controller_url, config.clone())?,
            ),
            crypto: crypto::CryptoService,
            badges: BadgeService::new(HttpClient::new(&network.services.oracle, config.clone())?),
            dve: DVEService::new(HttpClient::new(&network.services.nexus, config.clone())?),
            treasury: TreasuryService::new(HttpClient::new(
                &network.services.oracle,
                config.clone(),
            )?),
            agents: AgentService::new(HttpClient::new(&controller_url, config.clone())?),
            network: NetworkService::new(HttpClient::new(
                &network.services.router,
                config.clone(),
            )?),
            factuality: FactualityService::new(HttpClient::new(&controller_url, config.clone())?),
            health: HealthService::new(HttpClient::new(&gateway_url, config.clone())?),
            config: ConfigService::new(HttpClient::new(&gateway_url, config.clone())?),
            transmission: TransmissionClient::new(HttpClient::new(
                &network.services.router,
                config.clone(),
            )?),
            actuarial: ActuarialService::new(HttpClient::new(&backend_url, config.clone())?),
            network_info: network,
        })
    }

    /// A successful health response means the selected KNIRV network is reachable.
    pub async fn is_connected(&self) -> bool {
        self.transaction.health().await.is_ok()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn unified_client_wires_all_service_clients() {
        let sdk = KnirvClient::new(ClientConfig {
            network: Network::LocalTestnet,
            ..Default::default()
        })
        .unwrap();
        assert_eq!(sdk.network_info.chain_id, "knirv-local-testnet");
        assert_eq!(
            sdk.crypto.sha256_string("knirv"),
            crypto::sha256_string("knirv")
        );
        let _ = (
            &sdk.oracled,
            &sdk.governance,
            &sdk.badges,
            &sdk.dve,
            &sdk.treasury,
            &sdk.agents,
            &sdk.network,
            &sdk.factuality,
            &sdk.health,
            &sdk.config,
            &sdk.transmission,
        );
    }

    #[tokio::test]
    async fn factuality_routes_the_node_does_not_serve_fail_loudly() {
        let sdk = KnirvClient::new(ClientConfig {
            network: Network::LocalTestnet,
            ..Default::default()
        })
        .unwrap();
        for err in [
            sdk.factuality
                .get_slice_info()
                .await
                .map(|_| ())
                .unwrap_err(),
            sdk.factuality
                .get_verification_history(None)
                .await
                .map(|_| ())
                .unwrap_err(),
            sdk.factuality
                .get_verification("v1")
                .await
                .map(|_| ())
                .unwrap_err(),
        ] {
            assert!(matches!(err, Error::Api { status: 501, .. }), "{err}");
        }
        // The real route validates its input before any request is made.
        let empty = crate::types::FactualityCheckRequest::default();
        assert!(matches!(
            sdk.factuality.check(&empty).await.unwrap_err(),
            Error::Validation(_)
        ));
    }
}
