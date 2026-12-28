package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// azureCloudNotSupportedMessage and genericCloudNotSupportedMessage are the
// single source of truth for the AZURE/GENERIC rejection, shared between each
// resource's ValidateConfig (plan-time guard - catches the
// common case where the value is already known in the config) and
// buildProviderConfig's runtime check below (kept as the last line of
// defense for a value that's still unknown at plan time, e.g. interpolated
// from another resource's computed output). Both call sites must produce the
// exact same text so the two behave as one guard with two trigger points,
// not two different messages a user could see for the same limitation.
//
// The Anyscale Platform API genuinely supports AZURE (Kubernetes compute
// stack only) and GENERIC clouds - this is a provider-side gap, not a
// platform limitation. The message deliberately does not promise a timeline.
const genericCloudNotSupportedMessage = "generic clouds are not yet supported by this provider"

// validateAzureK8SOnly is the plan-time guard shared by CloudResource and
// CloudResourceResource's ValidateConfig for the AZURE provider (AKS):
// Anyscale does not support Azure VM clouds (confirmed against the backend's
// own validator, which rejects AZURE/GENERIC for any compute_stack other than
// K8S), and an Azure cloud's object storage bucket must be a full abfss://
// URI - unlike AWS/GCP, buildProviderConfig's AZURE case does not auto-prepend
// a scheme, so a bare bucket name would be sent to the API verbatim and
// silently fail to resolve as valid Azure storage rather than erroring
// clearly. Surfacing both checks here, at plan time, means a user seeing this
// error never gets as far as a real (and, for the compute_stack case, always
// rejected) POST /api/v2/clouds call.
func validateAzureK8SOnly(ctx context.Context, computeStack string, objectStorage types.Object) diag.Diagnostics {
	var diags diag.Diagnostics

	if computeStack != "K8S" {
		diags.AddAttributeError(
			path.Root("compute_stack"),
			"Azure Requires Kubernetes Compute Stack",
			"azure clouds only support compute_stack = \"K8S\" - Anyscale does not support Azure VM clouds. Set compute_stack = \"K8S\", or use a different cloud_provider for a VM cloud.",
		)
		return diags
	}

	if objectStorage.IsNull() || objectStorage.IsUnknown() {
		return diags
	}

	var osModel ObjectStorageModel
	asDiags := objectStorage.As(ctx, &osModel, basetypes.ObjectAsOptions{})
	diags.Append(asDiags...)
	if asDiags.HasError() || osModel.BucketName.IsNull() || osModel.BucketName.IsUnknown() {
		return diags
	}

	if bucket := osModel.BucketName.ValueString(); bucket != "" && !strings.HasPrefix(bucket, "abfss://") {
		diags.AddAttributeError(
			path.Root("object_storage").AtName("bucket_name"),
			"Azure Object Storage Requires abfss:// URI",
			fmt.Sprintf("azure object storage must be a full abfss:// URI (e.g. abfss://<container>@<account>.dfs.core.windows.net); got %q. Unlike AWS/GCP, this provider does not auto-prepend a scheme for Azure - pass the complete URI the same way you would to `anyscale cloud register --cloud-storage-bucket-name`. See https://docs.anyscale.com/reference/cli/cloud#cloud-cli for details.", bucket),
		)
	}

	return diags
}

// validateMountPathSupported rejects file_storage.mount_path on AWS, where
// the backend genuinely has no field to store it, confirmed by live-infra
// readback: AWSNFSResources has only
// efs_id/mount_target_ip, no path field - a live apply-then-readback showed
// the value silently discarded. GCP Filestore (root_dir) and Azure/Generic
// (their own NfsMountPath) both have a real field and are left alone here.
//
// The Kubernetes-native shared-storage mechanism
// (persistent_volume_claim/csi_ephemeral_volume_driver - also a path-less
// proto) is deliberately NOT checked here: the schema's own bidirectional
// stringvalidator.ConflictsWith already rejects mount_path alongside those
// two fields, so a second check here would just double the error for the
// same problem. Keying the AWS check off which fields are actually set (not
// off compute_stack) means a K8S cloud using mount_targets (not
// persistent_volume_claim/csi_ephemeral_volume_driver) still resolves to the
// provider's own real NFS field where one exists (GCP root_dir, Azure/Generic
// NfsMountPath).
func validateMountPathSupported(provider string, fileStorage *FileStorageModel) diag.Diagnostics {
	var diags diag.Diagnostics
	if fileStorage == nil {
		return diags
	}

	mountPathSet := !fileStorage.MountPath.IsNull() && !fileStorage.MountPath.IsUnknown() && fileStorage.MountPath.ValueString() != ""
	if !mountPathSet {
		return diags
	}

	if provider == "AWS" {
		diags.AddAttributeError(
			path.Root("file_storage").AtName("mount_path"),
			"mount_path Not Supported On AWS",
			"mount_path is a GCP Filestore / Azure NFS concept - AWS EFS-backed clouds have no backend field to store it, so the value is silently ignored rather than erroring (confirmed via a live create against the real API: the configured value never reaches the stored cloud). This is not a rejection of a valid setting, it is catching a config value that would otherwise silently do nothing. Remove mount_path; use mount_targets to specify EFS mount target addresses instead.",
		)
	}

	return diags
}

// rejectFieldOnK8S is the shared mechanics behind
// validateSubnetNamesSupported (GCP) and validateSubnetIDsSupported (AWS):
// both provider branches share the same underlying bug (a subnet-list
// conversion block gated only on the field being non-empty, not on
// compute_stack, that reassigns the same NetworkInfo the Kubernetes branch
// already wrote from kubernetes_config.zones - confirmed independently for
// both providers, cloud_deployment_model.go:44 then :162 for AWS or :215 for
// GCP). Deliberately takes the full title/message rather than assembling one
// from a field name: AWS's actual behavior is NOT symmetric with GCP (see
// validateSubnetIDsSupported), so a shared templated message would either
// overclaim or underclaim depending on which AWS attribute was set - only
// the "is this set, and is compute_stack K8S" condition and the
// AddAttributeError mechanics are genuinely shared.
func rejectFieldOnK8S(computeStack string, isFieldSet bool, attrPath path.Path, title, message string) diag.Diagnostics {
	var diags diag.Diagnostics
	if !isFieldSet || computeStack != "K8S" {
		return diags
	}
	diags.AddAttributeError(attrPath, title, message)
	return diags
}

// validateSubnetNamesSupported rejects gcp_config.subnet_names when
// compute_stack is K8S. subnet_names is a VM-compute concept - the backend's
// GCP-provider conversion branch that applies it is gated only on the field
// being non-empty, not on compute_stack, so it runs unconditionally after the
// K8S branch already wrote NetworkInfo from kubernetes_config.zones in the
// same function. This is a confirmed, real overwrite (traced precisely, not
// inferred, independently re-verified): the K8S-derived zone
// list is discarded and replaced with every zone in the region, each
// carrying the configured subnet id even though GKE never claimed those
// extra zones or that subnet - a genuine corruption of the cloud's
// registered networking, not a benign no-op. GKE networking comes entirely
// from kubernetes_config.zones; subnet_names has no role there. GCP VM
// clouds are unaffected and genuinely support multiple subnets - this is a
// real, intentional, tested backend feature, so a cardinality check that
// rejected more than one subnet_name on VM would be wrong.
func validateSubnetNamesSupported(computeStack string, gcpConfig *GCPConfigModel) diag.Diagnostics {
	if gcpConfig == nil {
		return nil
	}

	subnetNamesSet := !gcpConfig.SubnetNames.IsNull() && !gcpConfig.SubnetNames.IsUnknown() && len(gcpConfig.SubnetNames.Elements()) > 0
	return rejectFieldOnK8S(computeStack, subnetNamesSet,
		path.Root("gcp_config").AtName("subnet_names"),
		"subnet_names Not Supported On Kubernetes Compute",
		"subnet_names is a VM-compute concept - GKE networking comes entirely from kubernetes_config.zones. Setting subnet_names on a Kubernetes cloud does not just have no effect, it silently corrupts the registered networking: the backend discards the real zones and replaces them with every zone in the region, each carrying this subnet id (confirmed by tracing the actual conversion code, which applies subnet_names unconditionally after the Kubernetes zone list is written). Remove subnet_names for Kubernetes compute; it has no role there.",
	)
}

// validateSubnetIDsSupported rejects aws_config.subnet_ids and
// subnet_ids_to_az when compute_stack is K8S. Unlike the GCP case, this is
// NOT symmetric - traced precisely rather than assumed from the GCP shape.
// The AWS-provider conversion block shares the identical unguarded-clobber
// mechanism (same function, same NetworkInfo field, no compute_stack check),
// but only reaches it if a pre-existing, unrelated length guard passes
// (len(SubnetIds) == len(Zones)), and whether that guard passes depends on
// which of the two Terraform attributes was used, not on compute_stack:
//   - subnet_ids_to_az (map form) builds SubnetIDs and Zones together in
//     this provider's own expand code, always equal length, so it passes the
//     guard and reaches the real clobber - same corruption as GCP.
//   - subnet_ids (plain list form) never gets a matching Zones value from
//     this provider's expand code (or from the CLI's register command, or
//     from the backend's own VM-only auto-derivation), so it trips the
//     length guard first and produces a confusing, unrelated backend error
//     ("subnet IDs do not match zones") instead of ever reaching the write.
//
// Rejecting both anyway, not just the one that reaches the Go-level clobber:
// the user-facing mistake (AWS subnet config on a stack that does not use
// it) is identical either way, and the plain-list form falling through to a
// different confusing error today is an accident of this provider's own
// expand code, not a designed safeguard worth preserving.
func validateSubnetIDsSupported(computeStack string, awsConfig *AWSConfigModel) diag.Diagnostics {
	if awsConfig == nil {
		return nil
	}

	subnetIDsSet := !awsConfig.SubnetIDs.IsNull() && !awsConfig.SubnetIDs.IsUnknown() && len(awsConfig.SubnetIDs.Elements()) > 0
	subnetIDsToAZSet := !awsConfig.SubnetIDsToAZ.IsNull() && !awsConfig.SubnetIDsToAZ.IsUnknown() && len(awsConfig.SubnetIDsToAZ.Elements()) > 0
	if !subnetIDsSet && !subnetIDsToAZSet {
		return nil
	}

	attr := "subnet_ids"
	if subnetIDsToAZSet {
		attr = "subnet_ids_to_az"
	}
	if k8sDiags := rejectFieldOnK8S(computeStack, true,
		path.Root("aws_config").AtName(attr),
		fmt.Sprintf("%s Not Supported On Kubernetes Compute", attr),
		fmt.Sprintf("%s is a VM-compute concept - EKS networking comes entirely from kubernetes_config.zones. Setting it on a Kubernetes cloud does not do what you expect: depending on which subnet attribute is used it either silently corrupts the registered networking (subnet_ids_to_az) or triggers an unrelated backend error about subnet and zone counts not matching (subnet_ids) - confirmed by tracing the actual conversion code either way. Remove %s for Kubernetes compute; it has no role there.", attr, attr),
	); k8sDiags.HasError() {
		return k8sDiags
	}

	// No subnet-count validation here, deliberately: single-subnet clouds are
	// legal (the backend accepts them, and this provider has always created
	// them), so a >=2 plan-time check would hard-fail every plan of an
	// existing single-subnet cloud after upgrade. The CLI's verify_aws_subnets
	// two-subnet rule is an Anyscale-side requirement the API does not
	// enforce, and VPC membership/capacity are checkable only with local AWS
	// credentials anyway - the provider does not pretend to either.
	return nil
}

// listAllClouds returns every cloud from GET /api/v2/clouds across all pages,
// not just the first: reading one page made a valid name resolve to "not found"
// once an org's cloud list exceeded it. params carries any server-side filters
// (nil for none). The error is returned unwrapped so each caller keeps its own
// context.
func listAllClouds(ctx context.Context, client *Client, params url.Values) ([]CloudResult, error) {
	return PaginatedRequest(ctx, client, "/api/v2/clouds/", params,
		parseListPage("failed to parse clouds response", func(resp CloudsListResponse) ([]CloudResult, *string) {
			return resp.Results, resp.Metadata.NextPagingToken
		}),
	)
}

// findCloudIDByName looks for a cloud with the given name across every page of
// GET /api/v2/clouds. Cloud names are unique among non-deleted clouds, so at
// most one matches; "" means none does.
func findCloudIDByName(ctx context.Context, client *Client, name string) (string, error) {
	results, err := listAllClouds(ctx, client, nil)
	if err != nil {
		return "", fmt.Errorf("failed to list clouds: %w", err)
	}
	return cloudIDByName(results, name), nil
}

// resolvableByName reports whether a cloud may be the answer to a lookup by name. A cloud in
// DELETING or DELETED is going away or gone, so a name must not resolve to it: a lookup would
// otherwise hand back an ID that is about to disappear. Every other state stays resolvable,
// notably CREATING - an interrupted apply leaves its cloud there, and anyscale_cloud adopts it by
// name - and any state added later, which is why this is a denylist rather than a server-side
// state filter. Applied by the by-name lookups only; listings (listAllClouds itself,
// anyscale_clouds) keep every cloud.
func resolvableByName(c CloudResult) bool {
	return c.State != "DELETING" && c.State != "DELETED"
}

// cloudIDByName returns the ID of the cloud named name, or "" if none matches. Cloud names are
// unique per organization among non-deleted clouds, so at most one resolvable cloud can match.
func cloudIDByName(clouds []CloudResult, name string) string {
	for _, c := range clouds {
		if c.Name == name && resolvableByName(c) {
			return c.ID
		}
	}
	return ""
}

// ResolveCloudNameToID converts a cloud name to a cloud ID by querying the Anyscale API. It
// returns an error if no resolvable cloud has that name.
//
// This function consolidates the cloud name resolution logic that was previously
// duplicated across multiple resources and data sources.
//
// Example usage:
//
//	cloudID, err := ResolveCloudNameToID(ctx, r.client, cloudName)
//	if err != nil {
//	    resp.Diagnostics.AddError(
//	        "Cloud Name Resolution Failed",
//	        fmt.Sprintf("Failed to resolve cloud name '%s' to ID: %s", cloudName, err.Error()),
//	    )
//	    return
//	}
func ResolveCloudNameToID(ctx context.Context, client *Client, cloudName string) (string, error) {
	tflog.Debug(ctx, "Resolving cloud name to ID", map[string]any{"cloud_name": cloudName})

	results, err := listAllClouds(ctx, client, nil)
	if err != nil {
		return "", fmt.Errorf("failed to list clouds: %w", err)
	}

	matchedCloudID := cloudIDByName(results, cloudName)
	if matchedCloudID == "" {
		return "", fmt.Errorf("no cloud found with name '%s'", cloudName)
	}

	tflog.Info(ctx, "Resolved cloud name to ID", map[string]any{
		"cloud_name": cloudName,
		"cloud_id":   matchedCloudID,
	})

	return matchedCloudID, nil
}

// resolveCloudIDFilter resolves a data source's cloud_id/cloud_name filter pair down to a single
// cloud_id, shared by every data source that offers both (project(s), service(s)). If cloudName
// is null, cloudID's own value is returned unchanged. On resolution failure it adds an error
// diagnostic itself and returns ok=false; callers should return immediately in that case.
func resolveCloudIDFilter(ctx context.Context, client *Client, cloudID, cloudName types.String, diags *diag.Diagnostics) (resolvedCloudID string, ok bool) {
	if cloudName.IsNull() {
		return cloudID.ValueString(), true
	}

	name := cloudName.ValueString()
	tflog.Info(ctx, "Resolving cloud_name to cloud_id", map[string]any{"cloud_name": name})

	resolvedID, err := ResolveCloudNameToID(ctx, client, name)
	if err != nil {
		AddAPIError(diags, "resolve cloud name", err)
		return "", false
	}
	return resolvedID, true
}

// listCloudResources pages through every cloud resource (deployment) attached
// to a cloud. Both anyscale_cloud_resource and the anyscale_cloud data source
// need this same listing - centralizing it means there's exactly one place
// that paginates GET /clouds/{id}/resources instead of several copies that
// could drift (e.g. one paginating, one only reading page 1).
func listCloudResources(ctx context.Context, client *Client, cloudID string) ([]CloudDeploymentResult, error) {
	results, _, err := listCloudResourcesWithRaw(ctx, client, cloudID)
	return results, err
}

// listCloudResourcesWithRaw lists the cloud's resources and returns, next to
// the typed results, each deployment's raw JSON object keyed by
// cloud_resource_id. The in-place update path needs the raw objects: the
// PUT body echoes a block from the deployment's own JSON so that fields the
// typed structs do not model (kubernetes_config.custom_image_registry,
// object_storage.s3_addressing_style) survive the round trip - the backend
// clears any field a sent block leaves out. See
// docs/decisions/cloud-resource-inplace-update/README.md.
func listCloudResourcesWithRaw(ctx context.Context, client *Client, cloudID string) ([]CloudDeploymentResult, map[string]map[string]any, error) {
	type deployment struct {
		typed CloudDeploymentResult
		raw   map[string]any
	}
	type deploymentsPage struct {
		Results  []json.RawMessage `json:"results"`
		Metadata struct {
			NextPagingToken *string `json:"next_paging_token"`
		} `json:"metadata"`
	}
	pairs, err := PaginatedRequest(
		ctx, client, fmt.Sprintf("/api/v2/clouds/%s/resources", cloudID), nil,
		func(body []byte) ([]deployment, *string, error) {
			var page deploymentsPage
			if err := json.Unmarshal(body, &page); err != nil {
				return nil, nil, fmt.Errorf("failed to unmarshal cloud resources: %w", err)
			}
			out := make([]deployment, 0, len(page.Results))
			for _, item := range page.Results {
				var d CloudDeploymentResult
				if err := json.Unmarshal(item, &d); err != nil {
					return nil, nil, fmt.Errorf("failed to unmarshal a cloud resource: %w", err)
				}
				var m map[string]any
				if err := json.Unmarshal(item, &m); err != nil {
					return nil, nil, fmt.Errorf("failed to unmarshal a cloud resource object: %w", err)
				}
				out = append(out, deployment{typed: d, raw: m})
			}
			return out, page.Metadata.NextPagingToken, nil
		},
	)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list cloud resources: %w", err)
	}
	results := make([]CloudDeploymentResult, len(pairs))
	byID := make(map[string]map[string]any, len(pairs))
	for i, d := range pairs {
		results[i] = d.typed
		if d.typed.CloudResourceID != "" {
			byID[d.typed.CloudResourceID] = d.raw
		}
	}
	return results, byID, nil
}

// isHostedCloudResourcesError reports whether err from listCloudResources is the backend's
// rejection of the listing for an Anyscale-hosted cloud: a 400 whose detail says so. Such a cloud
// has no resources to list, so callers that can proceed without the listing may tolerate exactly
// this and nothing else (5xx, 403, network and decode errors all stay errors).
func isHostedCloudResourcesError(err error) bool {
	var statusErr *UnexpectedStatusError
	return errors.As(err, &statusErr) &&
		statusErr.StatusCode == http.StatusBadRequest &&
		strings.Contains(statusErr.Body, "Anyscale-hosted")
}

// findDefaultInCloudResources returns the resource flagged as the cloud's
// primary/default deployment, or nil if none is (a brand-new empty cloud has
// zero resources at all; a cloud with only non-default resources is possible
// in principle, though not through this provider).
func findDefaultInCloudResources(results []CloudDeploymentResult) *CloudDeploymentResult {
	for i := range results {
		if results[i].IsDefault {
			return &results[i]
		}
	}
	return nil
}

// defaultAWSVMExternalID returns the external_id to send on an AWS VM request:
// the configured value unchanged when non-empty, otherwise cloudID. The
// control plane assumes the control-plane role with exactly the external_id
// the request carries; the cloud foundation modules scope their trust policy
// to the cloud ID when no external ID is configured, so omitting it makes the
// role assumption fail. Only AWS VM deployments get the default: Kubernetes
// does not use aws_config.external_id for the role assumption, and GCP/Azure
// have no AWS role. The API blanks an external ID equal to the cloud ID on
// read, so a defaulted request leaves the attribute unset in Terraform.
func defaultAWSVMExternalID(current, cloudID, provider, computeStack string) string {
	if !strings.EqualFold(provider, "AWS") || !strings.EqualFold(computeStack, "VM") {
		return current
	}
	if current != "" {
		return current
	}
	return cloudID
}

// buildProviderConfig populates deployReq's AWSConfig/GCPConfig/KubernetesConfig/
// ObjectStorage/FileStorage fields for the given provider and compute_stack, applying the
// same AWS/GCP x VM/K8S required-vs-optional rules that anyscale_cloud and
// anyscale_cloud_resource both need. Consolidates what was previously near-identical
// branching duplicated in resource_cloud.go's addCloudResource and
// resource_cloud_resource.go's addProviderConfig - resource-agnostic, so
// both resources' Create paths call this directly rather than keeping their own copies.
//
// provider is normalized via strings.ToUpper so a lowercase/mixed-case value (e.g. "aws")
// still matches - see the case-normalization bugfix this consolidation builds on.
func buildProviderConfig(ctx context.Context, deployReq *CloudDeploymentRequest, provider, computeStack string, awsConfig, gcpConfig, azureConfig, kubernetesConfig, objectStorage, fileStorage types.Object) error {
	switch strings.ToUpper(provider) {
	case "AWS":
		if computeStack == "K8S" {
			// K8S: kubernetes_config + object_storage required, aws_config optional
			if err := setK8SDeployment(ctx, deployReq, "cloud_provider is AWS and compute_stack is K8S", "AWS K8S", "s3://", kubernetesConfig, objectStorage); err != nil {
				return err
			}
			if !awsConfig.IsNull() {
				if err := setAWSConfig(ctx, deployReq, awsConfig); err != nil {
					return err
				}
			}
		} else {
			// VM: aws_config required, object_storage optional
			if awsConfig.IsNull() {
				return fmt.Errorf("aws_config is required when cloud_provider is AWS and compute_stack is VM")
			}
			if err := setAWSConfig(ctx, deployReq, awsConfig); err != nil {
				return err
			}
			if !objectStorage.IsNull() {
				if err := setObjectStorage(ctx, deployReq, objectStorage, "s3://"); err != nil {
					return err
				}
			}
		}
		return setFileStorage(ctx, deployReq, fileStorage)

	case "GCP":
		if computeStack == "K8S" {
			// K8S: kubernetes_config + object_storage required, gcp_config optional
			if err := setK8SDeployment(ctx, deployReq, "cloud_provider is GCP and compute_stack is K8S", "GCP K8S", "gs://", kubernetesConfig, objectStorage); err != nil {
				return err
			}
			if !gcpConfig.IsNull() {
				if err := setGCPConfig(ctx, deployReq, gcpConfig); err != nil {
					return err
				}
			}
		} else {
			// VM: gcp_config required, object_storage optional
			if gcpConfig.IsNull() {
				return fmt.Errorf("gcp_config is required when cloud_provider is GCP and compute_stack is VM")
			}
			if err := setGCPConfig(ctx, deployReq, gcpConfig); err != nil {
				return err
			}
			if !objectStorage.IsNull() {
				if err := setObjectStorage(ctx, deployReq, objectStorage, "gs://"); err != nil {
					return err
				}
			}
		}
		return setFileStorage(ctx, deployReq, fileStorage)

	case "AZURE":
		// Azure is Kubernetes-only (confirmed against the backend's own
		// validator, which rejects AZURE for any compute_stack other than
		// K8S) - this defensive check is the last line of defense behind
		// ValidateConfig's plan-time guard (validateAzureK8SOnly), which
		// catches the common case where compute_stack is already known in
		// the config; this one covers a value that was still unknown at
		// plan time (e.g. interpolated from another resource).
		if computeStack != "K8S" {
			return fmt.Errorf("azure clouds only support compute_stack = \"K8S\" - Anyscale does not support Azure VM clouds")
		}

		// Azure object storage is a full abfss://container@account.dfs.core.windows.net
		// URI, never a bare bucket name - unlike AWS/GCP, there is no scheme
		// to auto-prepend here. ValidateConfig's validateAzureK8SOnly already
		// rejects a bucket_name that doesn't start with abfss:// at plan
		// time; pass it through completely verbatim.
		if err := setK8SDeployment(ctx, deployReq, "cloud_provider is AZURE", "AZURE K8S", "", kubernetesConfig, objectStorage); err != nil {
			return err
		}

		// azure_config is optional (tenant_id has no equivalent requirement
		// the way anyscale_operator_iam_identity does above).
		if !azureConfig.IsNull() {
			expanded, err := expandAzureConfig(ctx, azureConfig)
			if err != nil {
				return fmt.Errorf("failed to expand azure_config: %w", err)
			}
			deployReq.AzureConfig = expanded
		}
		return setFileStorage(ctx, deployReq, fileStorage)

	case "GENERIC":
		return fmt.Errorf("%s", genericCloudNotSupportedMessage)
	}

	return nil
}

// setK8SDeployment sets the request's kubernetes_config and object_storage for a
// Kubernetes cloud, both required. requiredWhen completes "X is required when
// ..." and kind names the cloud kind in the operator-identity error.
// bucketPrefix is the storage scheme prepended to a bare bucket name, or "" to
// pass bucket_name through verbatim. kubernetes_config is checked and set before
// object_storage, so a missing object_storage error leaves it set on deployReq.
func setK8SDeployment(ctx context.Context, deployReq *CloudDeploymentRequest, requiredWhen, kind, bucketPrefix string, kubernetesConfig, objectStorage types.Object) error {
	if kubernetesConfig.IsNull() {
		return fmt.Errorf("kubernetes_config is required when %s", requiredWhen)
	}
	k8sConfig, err := expandKubernetesConfig(ctx, kubernetesConfig)
	if err != nil {
		return fmt.Errorf("failed to expand kubernetes_config: %w", err)
	}
	if k8sConfig == nil || k8sConfig.AnyscaleOperatorIAMIdentity == "" {
		return fmt.Errorf("kubernetes_config.anyscale_operator_iam_identity is required for %s clouds", kind)
	}
	deployReq.KubernetesConfig = k8sConfig

	if objectStorage.IsNull() {
		return fmt.Errorf("object_storage is required when %s", requiredWhen)
	}
	return setObjectStorage(ctx, deployReq, objectStorage, bucketPrefix)
}

// setObjectStorage sets the request's object_storage, prepending bucketPrefix
// to a bucket name that does not already start with it. Only that one scheme
// is checked, so an AWS bucket "gs://x" becomes "s3://gs://x". An empty
// bucketPrefix passes bucket_name through verbatim.
func setObjectStorage(ctx context.Context, deployReq *CloudDeploymentRequest, objectStorage types.Object, bucketPrefix string) error {
	objStorage, err := expandObjectStorage(ctx, objectStorage)
	if err != nil {
		return fmt.Errorf("failed to expand object_storage: %w", err)
	}
	bucketName := objStorage.BucketName
	if bucketPrefix != "" && !strings.HasPrefix(bucketName, bucketPrefix) {
		bucketName = bucketPrefix + bucketName
	}
	deployReq.ObjectStorage = &ObjectStorage{
		BucketName: bucketName,
		Region:     objStorage.Region,
		Endpoint:   objStorage.Endpoint,
	}
	return nil
}

func setAWSConfig(ctx context.Context, deployReq *CloudDeploymentRequest, awsConfig types.Object) error {
	expanded, err := expandAWSConfig(ctx, awsConfig)
	if err != nil {
		return fmt.Errorf("failed to expand aws_config: %w", err)
	}
	deployReq.AWSConfig = expanded
	return nil
}

func setGCPConfig(ctx context.Context, deployReq *CloudDeploymentRequest, gcpConfig types.Object) error {
	expanded, err := expandGCPConfig(ctx, gcpConfig)
	if err != nil {
		return fmt.Errorf("failed to expand gcp_config: %w", err)
	}
	deployReq.GCPConfig = expanded
	return nil
}

// setFileStorage sets the request's optional file_storage; a null block is a
// no-op.
func setFileStorage(ctx context.Context, deployReq *CloudDeploymentRequest, fileStorage types.Object) error {
	if fileStorage.IsNull() {
		return nil
	}
	expanded, err := expandFileStorage(ctx, fileStorage)
	if err != nil {
		return fmt.Errorf("failed to expand file_storage: %w", err)
	}
	deployReq.FileStorage = expanded
	return nil
}

// bucketSchemePrefixes are the recognized cloud-storage URI scheme prefixes
// that stripBucketPrefix (cloud_config_flatten.go) and
// bucketNameSemanticEqualPlanModifier both treat as optional/equivalent to
// their bare form - s3:// for AWS, gs:// for GCP. Azure's abfss:// is a
// compound URI (container@account.dfs.core.windows.net) with no bare-name
// equivalent, so it is deliberately excluded here and always compared
// exactly - see buildProviderConfig's AZURE case, which never prepends or
// strips a scheme for it either.
var bucketSchemePrefixes = []string{"s3://", "gs://"}

// stripAnyBucketSchemePrefix removes a recognized cloud-storage scheme
// prefix from bucketName if present, otherwise returns it unchanged.
func stripAnyBucketSchemePrefix(bucketName string) string {
	for _, prefix := range bucketSchemePrefixes {
		if stripped := strings.TrimPrefix(bucketName, prefix); stripped != bucketName {
			return stripped
		}
	}
	return bucketName
}

// bucketNameSemanticEqualPlanModifier is the fix for the object_storage.bucket_name
// import round-trip bug found during the real GKE acceptance run: bucket_name is
// RequiresReplace, but it is Optional (not Computed), so Create can never legally
// rewrite it away from exactly what the user typed - state after a fresh apply
// holds the bare or scheme-prefixed form verbatim from config. ImportState,
// though, recovers the API's own canonical form via flattenObjectStorage's
// stripBucketPrefix, which only un-prefixes AWS's s3:// and never touches GCP's
// gs:// (see its doc comment: the API always returns GCP buckets gs://-prefixed,
// by design, matching the schema's own documented convention that GCP users
// write the prefix themselves). A GCP cloud whose bucket was written bare -
// exactly what the flagship gcp-gke-basic example's module output produced -
// therefore diverges the moment it is imported: state says "my-bucket", the
// freshly-imported value says "gs://my-bucket". Same bucket, and without this
// modifier RequiresReplace would force a destroy-and-recreate of a live, working
// cloud over nothing but a scheme prefix.
//
// This deliberately does NOT canonicalize to one form (always-prepend or
// always-strip): doing so would spuriously replace existing clouds whose config
// already uses the OTHER form. Instead, when the planned config value and the
// prior state value name the same bucket (differ only by a recognized scheme
// prefix), this keeps the state value - so RequiresReplace, which runs
// afterward in the same attribute's PlanModifiers list and compares plan
// against state, sees no change at all. Must be ordered BEFORE
// stringplanmodifier.RequiresReplace() in bucket_name's PlanModifiers list to
// take effect (plan modifiers thread PlanValue from one into the next).
type bucketNameSemanticEqualPlanModifier struct{}

func (m bucketNameSemanticEqualPlanModifier) Description(ctx context.Context) string {
	return "Treats a bucket name with or without its cloud-storage scheme prefix (s3://, gs://) as the same value, so a scheme-only difference between state and config does not force replacement."
}

func (m bucketNameSemanticEqualPlanModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m bucketNameSemanticEqualPlanModifier) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() || req.StateValue.IsUnknown() || req.PlanValue.IsNull() || req.PlanValue.IsUnknown() {
		return
	}
	if req.PlanValue.Equal(req.StateValue) {
		return
	}
	if stripAnyBucketSchemePrefix(req.PlanValue.ValueString()) == stripAnyBucketSchemePrefix(req.StateValue.ValueString()) {
		resp.PlanValue = req.StateValue
	}
}

// regionSemanticEqualPlanModifier documents the object_storage.region
// import ambiguity (verified directly against product backend source, then
// against a real live cloud, not assumed): backend/go/appsidecar/
// cloud_deployment_model.go's toExternalCloudDeployment emits
// object_storage.region ONLY when the stored bucket region differs from the
// stored deployment region; when they are equal the key comes back JSON
// null. updateInternalCloudResource (same file) stores an omitted region AS
// the deployment region, so "user never set region" and "user explicitly
// set region to the same value as the cloud" are byte-identical in storage
// before the read path ever runs - there is no real, non-null value the
// provider could recover for this case. A config that explicitly sets
// object_storage.region equal to the resource's own region therefore sees a
// null recovered state and, on the first plan, an in-place update that
// writes the value into state; from then on the plan is empty.
//
// The attribute updates in place
// (docs/decisions/cloud-resource-inplace-update/README.md); this modifier
// exists so the ambiguity above stays documented exactly where a future
// maintainer would otherwise re-add
// stringplanmodifier.RequiresReplace() and reintroduce a
// destroy-and-recreate of a live cloud over a value the backend cannot
// distinguish from null. Rewriting PlanValue to state's null here does not
// work: Terraform Core validates that a planned value must equal an
// explicit, known, non-null CONFIG value exactly for a non-Computed
// attribute (verified against a real acceptance run, not assumed).
type regionSemanticEqualPlanModifier struct{}

func (m regionSemanticEqualPlanModifier) Description(ctx context.Context) string {
	return "Treats object_storage.region as unchanged when it equals the resource's own region and the prior state has no region recorded, since the backend cannot distinguish an explicitly-matching region from one that was never set."
}

func (m regionSemanticEqualPlanModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m regionSemanticEqualPlanModifier) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	// object_storage.region updates in place; nothing is decided here. See
	// the type's doc comment for what this modifier guards against.
}

func stringSetsEqual(a, b []string) bool {
	setA := make(map[string]struct{}, len(a))
	for _, s := range a {
		setA[s] = struct{}{}
	}
	setB := make(map[string]struct{}, len(b))
	for _, s := range b {
		setB[s] = struct{}{}
	}
	if len(setA) != len(setB) {
		return false
	}
	for s := range setA {
		if _, ok := setB[s]; !ok {
			return false
		}
	}
	return true
}

// awsSubnetIDsPlanModifier governs aws_config.subnet_ids changes: AWS subnet
// changes update IN PLACE, never replaces (the resources PUT is the same route
// `anyscale cloud update` uses). One exception is refused outright, at plan
// time: changing the subnet SET through the list form. subnet_ids names no
// zones, so the backend would derive them from AWS and pair them positionally
// with the request order - live testing on real AWS (2026-11-09) showed the
// backend storing the WRONG subnet-AZ pairs on update (CREATE pairs
// correctly, so create keeps working). The replacement this used to be is strictly worse:
// destroying the cloud re-creates it through the same derivation. The map form
// (subnet_ids_to_az) names zones explicitly and updates in place, so the error
// points there.
//
// A reorder that names the same SET of subnets is not a change: the plan value
// is normalized to the state's element order, so it produces no diff and no
// in-place PUT. Element order never reaches the backend - the resources PUT
// regroups subnets by zone - so the state's order is the one to keep. The
// set-equal rewrite is accepted by Terraform Core (verified by a real
// resource.Test plan run; the earlier "provider produced invalid plan"
// precedent concerned rewriting a value to a DIFFERENT representation, not
// normalizing list order between equal sets).
//
// Unchanged config against a REFRESHED state (Read refreshes the live subnet
// set into state) reproduces the same error: diagnosing it as a set change is
// the designed guidance - the fix is adopting the map form either way.
//
// Create and destroy do nothing, as with RequiresReplace.
type awsSubnetIDsPlanModifier struct{}

func (awsSubnetIDsPlanModifier) Description(context.Context) string {
	return "Subnet changes update in place; a subnet_ids set change is refused at plan time because Anyscale derives zones itself and can pair them with the wrong subnets."
}

func (m awsSubnetIDsPlanModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (awsSubnetIDsPlanModifier) PlanModifyList(ctx context.Context, req planmodifier.ListRequest, resp *planmodifier.ListResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() || req.PlanValue.Equal(req.StateValue) {
		return
	}
	if req.PlanValue.IsUnknown() || req.PlanValue.IsNull() {
		// The plan dropped the list form (form switch to the map, or removal);
		// in-place Update records the planned form, nothing to refuse.
		return
	}
	// State's list is null when state holds the map form, or nothing yet:
	// read the map for the comparison set. Every decision about the list
	// form goes through decideSubnetListForm, shared with the Update-time
	// re-check, so the two can never disagree.
	var stateSubnetToAZ map[string]string
	stateMapKnown := !req.State.GetAttribute(ctx, path.Root("aws_config").AtName("subnet_ids_to_az"), &stateSubnetToAZ).HasError()
	refuse, keepStateOrder := decideSubnetListForm(ctx, req.PlanValue, req.StateValue, stateSubnetToAZ, stateMapKnown)
	if refuse {
		awsRefuseSubnetSetChange(&resp.Diagnostics, req.Path)
		return
	}
	if keepStateOrder {
		// Reorder of the same set: keep the state's order.
		resp.PlanValue = req.StateValue
	}
}

func awsRefuseSubnetSetChange(diags *diag.Diagnostics, p path.Path) {
	diags.AddAttributeError(p, awsSubnetSetChangeSummary, awsSubnetSetChangeDetail)
}

func mapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
