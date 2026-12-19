package provider

// Descriptions shared by the anyscale_service resource, the anyscale_service data source
// and the anyscale_services data source. Each attribute carries identical behavior, so
// one constant keeps the three from drifting.

const serveDeploymentDashboardEmbeddingURLDescription = "Embeddable variant of `serve_deployment_dashboard_url`."
const serveDeploymentDashboardURLDescription = "URL to a dashboard with graphs about a single deployment or replica of the service."
const serviceAutoRolloutEnabledDescription = "Whether this service uses automatic rollout."
const serviceBaseURLDescription = "The base URL of this service."
const serviceChecklistItemKindDescription = "The kind of resource this checklist row represents (e.g. `SERVICE`, `SERVICE_VERSION`, `LOAD_BALANCER`)."
const serviceChecklistItemLabelDescription = "User-facing label for this resource (e.g. `Cluster`, `Load Balancer`)."
const serviceChecklistItemStateDescription = "The state of this resource (e.g. `RUNNING`, `UNHEALTHY`, `STARTING`)."
const serviceChecklistItemUpdatedAtDescription = "When this row's state was last observed by the cluster manager. Null when the snapshot is missing a timestamp (older event)."
const serviceChecklistItemVersionDescription = "The service version this item belongs to. Null for items shared across versions (e.g. cloud networking)."
const serviceChecklistItemsVersionDescription = "The service version these checklist items belong to."
const serviceChecklistPerVersionDescription = "Per-version components (cluster, application, target group), one entry per active service version. Empty (not null) if none."
const serviceChecklistSharedDescription = "Components shared across all versions (load balancer, listener rule, DNS, TLS certificate). Empty (not null) if none."
const serviceChecklistVersionItemsDescription = "Per-component statuses for this version. Empty (not null) if none."
const serviceCreatedAtDescription = "Timestamp when the service was created."
const serviceCreatorIDDescription = "The ID of the user who created the service."
const serviceCurrentStateDescription = "The current state of this service (e.g. `RUNNING`, `UNHEALTHY`, `TERMINATED`)."
const serviceDashboardEmbeddingURLDescription = "Embeddable variant of `service_dashboard_url`."
const serviceDashboardURLDescription = "URL to a dashboard with graphs about the entire service."
const serviceEndedAtDescription = "Timestamp when the service was terminated. Null while the service is active."
const serviceErrorMessageDescription = "Error message from processing the most recent API request against this service, if any. Null otherwise."
const serviceHostnameDescription = "The hostname of the service."
const serviceStatusMessageDescription = "Reconciler-provided message describing the current state. Empty string, not null, when Anyscale has no message to report."
const serviceVersionComputeConfigIDDescription = "The ID of the compute configuration this version uses."
const serviceVersionConfiguredWeightDescription = "The configured traffic weight currently stored for this version, 0-100. During rollouts this may be an intermediate desired load-balancer weight rather than the live figure - see `current_weight`."
const serviceVersionConnectionIDsDescription = "The connection IDs associated with this service version. Null if the API does not report connections for this version."
const serviceVersionContainerImageIDDescription = "The ID of the cluster environment build (container image) this version runs."
const serviceVersionCreatedAtDescription = "Timestamp when this version was created."
const serviceVersionCurrentStateDescription = "The current state of this service version (e.g. `RUNNING`, `STARTING`, `UNHEALTHY`)."
const serviceVersionCurrentWeightDescription = "The current percentage of live traffic observed for this version, 0-100. Null if not currently observed."
const serviceVersionIDDescription = "The unique identifier of this service version."
const serviceVersionProductionJobIDsDescription = "The production job IDs associated with this service version. Empty (not null) if none."
const serviceVersionRayServeConfigDescription = "The Ray Serve config for this version, as a JSON string. Use `jsondecode()` to read its fields."
const serviceVersionTargetWeightDescription = "The intended final traffic weight for this version, 0-100, when known. Null otherwise."
const serviceVersionVersionStringDescription = "The version string identifier for this version."

// serviceObservabilityURLsDescription is used by the resource and both data sources.
const serviceObservabilityURLsDescription = "Dashboard URLs for this service. Null until the service finishes its first reconcile; once present, each URL is null if Anyscale has none to report yet."
