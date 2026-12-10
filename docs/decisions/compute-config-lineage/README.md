# Compute config lineage: recorded API behavior (raw log)

Probes against `https://console.anyscale.com/api/v2` in the test org, on the static test cloud,
each with one throwaway name. Everything created was archived at the end (steps cleanup, C1: no
non-archived rows remain). Ids of users, the org and the cloud are redacted; response bodies
are otherwise verbatim.

## Findings

1. **Takeover confirmed (A1, A2).** A second `POST /compute_templates/` with the same
   name and cloud and `new_version=true` returns 201 with `version: 2` and a new `cpt_` id,
   i.e. it extends the existing lineage. No error, no warning.
2. **Archive is lineage-wide (A4, A5).** Archiving through the version-1 id leaves the
   version-2 row with `archived_at` set. A NOT_ARCHIVED search then returns nothing (A6).
3. **Re-create after archive is a 409, not a 400 and not a fresh lineage (B1).**
   `409 {"error": {"detail": "Compute config with name <name> already exists."}}`. The backend's
   "Cannot create a new version of an archived compute config" 400 is not reached, and there
   is no second lineage with a version 1. An archived lineage keeps holding its name.
4. The search (A3) returns only the latest version of a lineage by default.
5. **`new_version=false` never extends a lineage (probe 2, D1-D3).** On a fresh name it
   returns 201 with `version: 1` (D1). On a name that already has a live lineage it returns
   409 "already exists" (D2). `new_version=true` still returns version 2 (D3), so Update's
   versioning is unaffected. Create therefore sends `new_version=false`: a config created
   between Create's lookup and its POST is refused by the backend instead of adopted.

# G1 log: compute_templates new_version lineage behavior (2026-12-03T01:39:16Z)
name=tfacc-r18-32a12c24 cloud=cld_STATIC_REDACTED (static test cloud, sandbox org)
### A1 out-of-band create (new_version=true, first)
POST /api/v2/compute_templates/
request body:
{"name":"tfacc-r18-32a12c24","anonymous":false,"new_version":true,"config":{"cloud_id":"cld_STATIC_REDACTED","head_node_type":{"name":"head","instance_type":"m5.large"}}}
status: 201
response body:
{
 "result": {
  "id": "cpt_78wbhkyf6az4kmrmf1u4zxccfb",
  "name": "tfacc-r18-32a12c24",
  "creator_id": "usr_REDACTED",
  "organization_id": "org_REDACTED",
  "project_id": null,
  "created_at": "2026-12-03T01:39:16.856393+00:00",
  "last_modified_at": "2026-12-03T01:39:16.856393+00:00",
  "deleted_at": null,
  "archived_at": null,
  "config": {
   "cloud_id": "cld_STATIC_REDACTED",
   "maximum_uptime_minutes": null,
   "deployment_configs": null,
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

### A2 provider-shaped create, same name+cloud, new_version=true
POST /api/v2/compute_templates/
request body:
{"name":"tfacc-r18-32a12c24","anonymous":false,"new_version":true,"config":{"cloud_id":"cld_STATIC_REDACTED","head_node_type":{"name":"head","instance_type":"m5.large"}}}
status: 201
response body:
{
 "result": {
  "id": "cpt_p55mt77w7q7dtbegme66ytnxrk",
  "name": "tfacc-r18-32a12c24",
  "creator_id": "usr_REDACTED",
  "organization_id": "org_REDACTED",
  "project_id": null,
  "created_at": "2026-12-03T01:39:17.492717+00:00",
  "last_modified_at": "2026-12-03T01:39:17.492717+00:00",
  "deleted_at": null,
  "archived_at": null,
  "config": {
   "cloud_id": "cld_STATIC_REDACTED",
   "maximum_uptime_minutes": null,
   "deployment_configs": null,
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
  "version": 2,
  "anonymous": false
 }
}

### A3 search NOT_ARCHIVED by name
POST /api/v2/compute_templates/search?count=100
request body:
{"name":{"equals":"tfacc-r18-32a12c24"},"include_anonymous":false,"archive_status":"NOT_ARCHIVED"}
status: 200
response body:
{
 "results": [
  {
   "id": "cpt_p55mt77w7q7dtbegme66ytnxrk",
   "name": "tfacc-r18-32a12c24",
   "creator_id": "usr_REDACTED",
   "organization_id": "org_REDACTED",
   "project_id": null,
   "created_at": "2026-12-03T01:39:17.492717+00:00",
   "last_modified_at": "2026-12-03T01:39:17.492717+00:00",
   "deleted_at": null,
   "archived_at": null,
   "config": {
    "cloud_id": "cld_STATIC_REDACTED",
    "maximum_uptime_minutes": null,
    "deployment_configs": null,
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
     "name": "<static test cloud>",
     "provider": "AWS",
     "is_k8s": false,
     "is_aioa": false,
     "cluster_management_stack_version": "v2",
     "is_private_cloud": false,
     "customer_aggregated_logs_enabled": false
    }
   },
   "version": 2,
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

### A4 archive (via first id)
POST /api/v2/compute_templates/cpt_78wbhkyf6az4kmrmf1u4zxccfb/archive
status: 204
response body:


### A5 search ALL by name after archive
POST /api/v2/compute_templates/search?count=100
request body:
{"name":{"equals":"tfacc-r18-32a12c24"},"include_anonymous":false,"archive_status":"ALL"}
status: 200
response body:
{
 "results": [
  {
   "id": "cpt_p55mt77w7q7dtbegme66ytnxrk",
   "name": "tfacc-r18-32a12c24",
   "creator_id": "usr_REDACTED",
   "organization_id": "org_REDACTED",
   "project_id": null,
   "created_at": "2026-12-03T01:39:17.492717+00:00",
   "last_modified_at": "2026-12-03T01:39:17.492717+00:00",
   "deleted_at": null,
   "archived_at": "2026-12-03T01:39:18.416750+00:00",
   "config": {
    "cloud_id": "cld_STATIC_REDACTED",
    "maximum_uptime_minutes": null,
    "deployment_configs": null,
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
     "name": "<static test cloud>",
     "provider": "AWS",
     "is_k8s": false,
     "is_aioa": false,
     "cluster_management_stack_version": "v2",
     "is_private_cloud": false,
     "customer_aggregated_logs_enabled": false
    }
   },
   "version": 2,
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

### A6 search NOT_ARCHIVED by name after archive
POST /api/v2/compute_templates/search?count=100
request body:
{"name":{"equals":"tfacc-r18-32a12c24"},"include_anonymous":false,"archive_status":"NOT_ARCHIVED"}
status: 200
response body:
{
 "results": [],
 "metadata": {
  "total": 0,
  "total_is_lower_bound": false,
  "next_paging_token": null
 }
}

### B1 provider-shaped create after archive (new_version=true)
POST /api/v2/compute_templates/
request body:
{"name":"tfacc-r18-32a12c24","anonymous":false,"new_version":true,"config":{"cloud_id":"cld_STATIC_REDACTED","head_node_type":{"name":"head","instance_type":"m5.large"}}}
status: 409
response body:
{
 "error": {
  "detail": "Compute config with name tfacc-r18-32a12c24 already exists."
 }
}

### B2 search ALL by name
POST /api/v2/compute_templates/search?count=100
request body:
{"name":{"equals":"tfacc-r18-32a12c24"},"include_anonymous":false,"archive_status":"ALL"}
status: 200
response body:
{
 "results": [
  {
   "id": "cpt_p55mt77w7q7dtbegme66ytnxrk",
   "name": "tfacc-r18-32a12c24",
   "creator_id": "usr_REDACTED",
   "organization_id": "org_REDACTED",
   "project_id": null,
   "created_at": "2026-12-03T01:39:17.492717+00:00",
   "last_modified_at": "2026-12-03T01:39:17.492717+00:00",
   "deleted_at": null,
   "archived_at": "2026-12-03T01:39:18.416750+00:00",
   "config": {
    "cloud_id": "cld_STATIC_REDACTED",
    "maximum_uptime_minutes": null,
    "deployment_configs": null,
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
     "name": "<static test cloud>",
     "provider": "AWS",
     "is_k8s": false,
     "is_aioa": false,
     "cluster_management_stack_version": "v2",
     "is_private_cloud": false,
     "customer_aggregated_logs_enabled": false
    }
   },
   "version": 2,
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

ids: cpt_78wbhkyf6az4kmrmf1u4zxccfb cpt_p55mt77w7q7dtbegme66ytnxrk
### cleanup archive cpt_p55mt77w7q7dtbegme66ytnxrk
POST /api/v2/compute_templates/cpt_p55mt77w7q7dtbegme66ytnxrk/archive
status: 204
response body:


### cleanup archive cpt_78wbhkyf6az4kmrmf1u4zxccfb
POST /api/v2/compute_templates/cpt_78wbhkyf6az4kmrmf1u4zxccfb/archive
status: 204
response body:


### C1 final search ALL
POST /api/v2/compute_templates/search?count=100
request body:
{"name":{"equals":"tfacc-r18-32a12c24"},"include_anonymous":false,"archive_status":"NOT_ARCHIVED"}
status: 200
response body:
{
 "results": [],
 "metadata": {
  "total": 0,
  "total_is_lower_bound": false,
  "next_paging_token": null
 }
}

# Probe 2: new_version=false (2026-12-03T02:19:59Z) name=tfacc-r18-4d5cb47e
### D1 create, new_version=false, fresh name
POST /api/v2/compute_templates/
request body:
{"name":"tfacc-r18-4d5cb47e","anonymous":false,"new_version":false,"config":{"cloud_id":"cld_STATIC_REDACTED","head_node_type":{"name":"head","instance_type":"m5.large"}}}
status: 201
response body:
{
 "result": {
  "id": "cpt_jz18f3d6llyujpmsldvm7c15cj",
  "name": "tfacc-r18-4d5cb47e",
  "creator_id": "usr_REDACTED",
  "organization_id": "org_REDACTED",
  "project_id": null,
  "created_at": "2026-12-03T02:20:00.413388+00:00",
  "last_modified_at": "2026-12-03T02:20:00.413388+00:00",
  "deleted_at": null,
  "archived_at": null,
  "config": {
   "cloud_id": "cld_STATIC_REDACTED",
   "maximum_uptime_minutes": null,
   "deployment_configs": null,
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

### D2 create again, new_version=false, same name+cloud (live lineage)
POST /api/v2/compute_templates/
request body:
{"name":"tfacc-r18-4d5cb47e","anonymous":false,"new_version":false,"config":{"cloud_id":"cld_STATIC_REDACTED","head_node_type":{"name":"head","instance_type":"m5.large"}}}
status: 409
response body:
{
 "error": {
  "detail": "Compute config with name tfacc-r18-4d5cb47e already exists."
 }
}

### D3 explicit new_version=true on live lineage (update path)
POST /api/v2/compute_templates/
request body:
{"name":"tfacc-r18-4d5cb47e","anonymous":false,"new_version":true,"config":{"cloud_id":"cld_STATIC_REDACTED","head_node_type":{"name":"head","instance_type":"m5.large"}}}
status: 201
response body:
{
 "result": {
  "id": "cpt_yf7ehmx6e7yqc9m31na4mwm6r2",
  "name": "tfacc-r18-4d5cb47e",
  "creator_id": "usr_REDACTED",
  "organization_id": "org_REDACTED",
  "project_id": null,
  "created_at": "2026-12-03T02:20:01.537592+00:00",
  "last_modified_at": "2026-12-03T02:20:01.537592+00:00",
  "deleted_at": null,
  "archived_at": null,
  "config": {
   "cloud_id": "cld_STATIC_REDACTED",
   "maximum_uptime_minutes": null,
   "deployment_configs": null,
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
  "version": 2,
  "anonymous": false
 }
}

### D4 search NOT_ARCHIVED
POST /api/v2/compute_templates/search?count=100
request body:
{"name":{"equals":"tfacc-r18-4d5cb47e"},"cloud_id":"cld_STATIC_REDACTED","include_anonymous":false,"archive_status":"NOT_ARCHIVED"}
status: 200
response body:
{
 "results": [
  {
   "id": "cpt_yf7ehmx6e7yqc9m31na4mwm6r2",
   "name": "tfacc-r18-4d5cb47e",
   "creator_id": "usr_REDACTED",
   "organization_id": "org_REDACTED",
   "project_id": null,
   "created_at": "2026-12-03T02:20:01.537592+00:00",
   "last_modified_at": "2026-12-03T02:20:01.537592+00:00",
   "deleted_at": null,
   "archived_at": null,
   "config": {
    "cloud_id": "cld_STATIC_REDACTED",
    "maximum_uptime_minutes": null,
    "deployment_configs": null,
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
   "version": 2,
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

### cleanup archive cpt_yf7ehmx6e7yqc9m31na4mwm6r2
POST /api/v2/compute_templates/cpt_yf7ehmx6e7yqc9m31na4mwm6r2/archive
status: 204
response body:

### cleanup archive cpt_jz18f3d6llyujpmsldvm7c15cj
POST /api/v2/compute_templates/cpt_jz18f3d6llyujpmsldvm7c15cj/archive
status: 204
response body:

### D5 final search NOT_ARCHIVED (expect none)
POST /api/v2/compute_templates/search?count=100
request body:
{"name":{"equals":"tfacc-r18-4d5cb47e"},"cloud_id":"cld_STATIC_REDACTED","include_anonymous":false,"archive_status":"NOT_ARCHIVED"}
status: 200
response body:
{
 "results": [],
 "metadata": {
  "total": 0,
  "total_is_lower_bound": false,
  "next_paging_token": null
 }
}
