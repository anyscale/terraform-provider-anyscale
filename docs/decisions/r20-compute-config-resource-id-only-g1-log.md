# R20 G1 (attempt 2: top-level head_node_type added, which the API requires): deployment_configs entries carrying only cloud_resource_id (2026-12-03T02:35:39Z) name=tfacc-r20-84da1fec
### E1 create, ONE deployment entry with only cloud_resource_id
POST /api/v2/compute_templates/
request body:
{"name":"tfacc-r20-84da1fec","anonymous":false,"new_version":false,"config":{"cloud_id":"cld_STATIC_REDACTED","head_node_type":{"name":"head","instance_type":"m5.large"},"deployment_configs":[{"cloud_resource_id":"cldrsrc_STATIC_REDACTED","head_node_type":{"name":"head","instance_type":"m5.large"}}]}}
status: 201
response body:
{
 "result": {
  "id": "cpt_uqiawaiur754u2uce1gmr54bpk",
  "name": "tfacc-r20-84da1fec",
  "creator_id": "usr_REDACTED",
  "organization_id": "org_REDACTED",
  "project_id": null,
  "created_at": "2026-12-03T02:35:39.511477+00:00",
  "last_modified_at": "2026-12-03T02:35:39.511477+00:00",
  "deleted_at": null,
  "archived_at": null,
  "config": {
   "cloud_id": "cld_STATIC_REDACTED",
   "maximum_uptime_minutes": null,
   "deployment_configs": [
    {
     "cloud_deployment": null,
     "cloud_resource_id": "cldrsrc_STATIC_REDACTED",
     "allowed_azs": null,
     "head_node_type": {
      "name": "head",
      "instance_type": "m5.large",
      "resources": null,
      "physical_resources": null,
      "required_resources": null,
      "labels": null,
      "required_labels": null,
      "aws_advanced_configurations_json": null,
      "gcp_advanced_configurations_json": null,
      "advanced_configurations_json": null,
      "flags": {}
     },
     "worker_node_types": [],
     "advanced_configurations_json": null,
     "auto_select_worker_config": false,
     "flags": {}
    }
   ],
   "max_workers": null,
   "region": null,
   "allowed_azs": null,
   "head_node_type": {
    "name": "head",
    "instance_type": "m5.large",
    "resources": null,
    "physical_resources": null,
    "required_resources": null,
    "labels": null,
    "required_labels": null,
    "aws_advanced_configurations_json": null,
    "gcp_advanced_configurations_json": null,
    "advanced_configurations_json": null,
    "flags": {}
   },
   "worker_node_types": [],
   "aws_advanced_configurations_json": null,
   "gcp_advanced_configurations_json": null,
   "advanced_configurations_json": null,
   "auto_select_worker_config": false,
   "flags": {},
   "idle_termination_minutes": 120
  },
  "version": 1,
  "anonymous": false
 }
}

### E2 GET the created config
GET /api/v2/compute_templates/cpt_uqiawaiur754u2uce1gmr54bpk
status: 200
response body:
{
 "result": {
  "id": "cpt_uqiawaiur754u2uce1gmr54bpk",
  "name": "tfacc-r20-84da1fec",
  "creator_id": "usr_REDACTED",
  "organization_id": "org_REDACTED",
  "project_id": null,
  "created_at": "2026-12-03T02:35:39.511477+00:00",
  "last_modified_at": "2026-12-03T02:35:39.511477+00:00",
  "deleted_at": null,
  "archived_at": null,
  "config": {
   "cloud_id": "cld_STATIC_REDACTED",
   "maximum_uptime_minutes": null,
   "deployment_configs": [
    {
     "cloud_deployment": null,
     "cloud_resource_id": "cldrsrc_STATIC_REDACTED",
     "allowed_azs": null,
     "head_node_type": {
      "name": "head",
      "instance_type": "m5.large",
      "resources": null,
      "physical_resources": null,
      "required_resources": null,
      "labels": null,
      "required_labels": null,
      "aws_advanced_configurations_json": null,
      "gcp_advanced_configurations_json": null,
      "advanced_configurations_json": null,
      "flags": {}
     },
     "worker_node_types": [],
     "advanced_configurations_json": null,
     "auto_select_worker_config": false,
     "flags": {}
    }
   ],
   "max_workers": null,
   "region": null,
   "allowed_azs": null,
   "head_node_type": {
    "name": "head",
    "instance_type": "m5.large",
    "resources": null,
    "physical_resources": null,
    "required_resources": null,
    "labels": null,
    "required_labels": null,
    "aws_advanced_configurations_json": null,
    "gcp_advanced_configurations_json": null,
    "advanced_configurations_json": null,
    "flags": {}
   },
   "worker_node_types": [],
   "aws_advanced_configurations_json": null,
   "gcp_advanced_configurations_json": null,
   "advanced_configurations_json": null,
   "auto_select_worker_config": false,
   "flags": {},
   "idle_termination_minutes": 120,
   "cloud": {
    "id": "cld_STATIC_REDACTED",
    "name": "tfp-test-aws-useast1-STATIC",
    "provider": "AWS",
    "is_k8s": false,
    "is_aioa": false,
    "cluster_management_stack_version": "v2",
    "is_private_cloud": false,
    "customer_aggregated_logs_enabled": false
   }
  },
  "version": 1,
  "anonymous": false,
  "creator": {
   "id": "usr_REDACTED",
   "name": "REDACTED",
   "username": "REDACTED",
   "email": "REDACTED",
   "lastname": null,
   "deleted_at": null
  }
 }
}

### E3 search (what the data source reads)
POST /api/v2/compute_templates/search?count=100
request body:
{"name":{"equals":"tfacc-r20-84da1fec"},"cloud_id":"cld_STATIC_REDACTED","include_anonymous":false,"archive_status":"NOT_ARCHIVED"}
status: 200
response body:
{
 "results": [
  {
   "id": "cpt_uqiawaiur754u2uce1gmr54bpk",
   "name": "tfacc-r20-84da1fec",
   "creator_id": "usr_REDACTED",
   "organization_id": "org_REDACTED",
   "project_id": null,
   "created_at": "2026-12-03T02:35:39.511477+00:00",
   "last_modified_at": "2026-12-03T02:35:39.511477+00:00",
   "deleted_at": null,
   "archived_at": null,
   "config": {
    "cloud_id": "cld_STATIC_REDACTED",
    "maximum_uptime_minutes": null,
    "deployment_configs": [
     {
      "cloud_deployment": null,
      "cloud_resource_id": "cldrsrc_STATIC_REDACTED",
      "allowed_azs": null,
      "head_node_type": {
       "name": "head",
       "instance_type": "m5.large",
       "resources": null,
       "physical_resources": null,
       "required_resources": null,
       "labels": null,
       "required_labels": null,
       "aws_advanced_configurations_json": null,
       "gcp_advanced_configurations_json": null,
       "advanced_configurations_json": null,
       "flags": {}
      },
      "worker_node_types": [],
      "advanced_configurations_json": null,
      "auto_select_worker_config": false,
      "flags": {}
     }
    ],
    "max_workers": null,
    "region": null,
    "allowed_azs": null,
    "head_node_type": {
     "name": "head",
     "instance_type": "m5.large",
     "resources": null,
     "physical_resources": null,
     "required_resources": null,
     "labels": null,
     "required_labels": null,
     "aws_advanced_configurations_json": null,
     "gcp_advanced_configurations_json": null,
     "advanced_configurations_json": null,
     "flags": {}
    },
    "worker_node_types": [],
    "aws_advanced_configurations_json": null,
    "gcp_advanced_configurations_json": null,
    "advanced_configurations_json": null,
    "auto_select_worker_config": false,
    "flags": {},
    "idle_termination_minutes": 120,
    "cloud": {
     "id": "cld_STATIC_REDACTED",
     "name": "tfp-test-aws-useast1-STATIC",
     "provider": "AWS",
     "is_k8s": false,
     "is_aioa": false,
     "cluster_management_stack_version": "v2",
     "is_private_cloud": false,
     "customer_aggregated_logs_enabled": false
    }
   },
   "version": 1,
   "anonymous": false,
   "creator": {
    "id": "usr_REDACTED",
    "name": "REDACTED",
    "username": "REDACTED",
    "email": "REDACTED",
    "lastname": null,
    "deleted_at": null
   }
  }
 ],
 "metadata": {
  "total": 1,
  "total_is_lower_bound": false,
  "next_paging_token": null
 }
}

### E4 create, TWO entries (same resource id; the sandbox cloud has one resource)
POST /api/v2/compute_templates/
request body:
{"name":"tfacc-r20-84da1fec-b","anonymous":false,"new_version":false,"config":{"cloud_id":"cld_STATIC_REDACTED","head_node_type":{"name":"head","instance_type":"m5.large"},"deployment_configs":[{"cloud_resource_id":"cldrsrc_STATIC_REDACTED","head_node_type":{"name":"head","instance_type":"m5.large"}},{"cloud_resource_id":"cldrsrc_STATIC_REDACTED","head_node_type":{"name":"head","instance_type":"m5.xlarge"}}]}}
status: 422
response body:
{
 "error": {
  "detail": "Validation Error: duplicate cloud deployment ID detected: cldrsrc_STATIC_REDACTED"
 }
}

### cleanup archive cpt_uqiawaiur754u2uce1gmr54bpk
POST /api/v2/compute_templates/cpt_uqiawaiur754u2uce1gmr54bpk/archive
status: 204
response body:
