package acctest

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// TestAccCloudResourceResource_MemoryDBNameOnlyImportIsNoOp proves that an
// AWS VM cloud resource configured with memorydb_cluster_name alone imports
// with a no-op plan when the cloud-resource listing omits the MemoryDB ARN
// and endpoint, as the real API does. Setting either attribute in the config
// instead makes the import plan want to replace the primary resource and the
// import is refused. EFS is present alongside it (one zoneless mount target).
// The shared awsExternalIDMock serves the real list shape; its trust policy
// accepts the configured external ID.
func TestAccCloudResourceResource_MemoryDBNameOnlyImportIsNoOp(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const (
		cloudID = "cld_memorydb_name_only_import"
		name    = "p"
	)
	server, mock := newAWSExternalIDMock(t, cloudID, name)
	mock.trustID = "ext-1"

	config := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_cloud_resource" "test" {
  cloud_id      = %q
  name          = %q
  compute_stack = "VM"
  region        = "us-west-2"

  aws_config {
    vpc_id = "vpc-1"
    subnet_ids_to_az = {
      "subnet-a" = "us-west-2a"
      "subnet-b" = "us-west-2b"
    }
    security_group_ids        = ["sg-1"]
    controlplane_iam_role_arn = "arn:aws:iam::123456789012:role/cp"
    dataplane_iam_role_arn    = "arn:aws:iam::123456789012:role/dp"
    external_id               = "ext-1"
    memorydb_cluster_name     = "mdb"
  }

  object_storage {
    bucket_name = "b"
  }

  file_storage {
    file_storage_id = "fs-1"
    mount_targets   = [{ address = "10.0.0.1" }]
  }
}
`, cloudID, name)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				Config:          config,
				ResourceName:    "anyscale_cloud_resource.test",
				ImportState:     true,
				ImportStateKind: resource.ImportBlockWithID,
				ImportStateId:   cloudID + ":" + name,
			},
		},
	})
}
