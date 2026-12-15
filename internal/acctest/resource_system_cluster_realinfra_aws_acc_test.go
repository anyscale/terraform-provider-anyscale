package acctest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/config"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const (
	awsTestAccountEnv = "ANYSCALE_TEST_AWS_ACCOUNT_ID"
	awsTestRegionEnv  = "ANYSCALE_TEST_AWS_REGION"
	awsVMConfigDir    = "testdata/system_cluster_aws_vm"
)

// TestAccSystemClusterResource_RealInfraAWSVMCloud runs the destroy behavior of
// anyscale_system_cluster against a throwaway AWS VM cloud that the test builds and destroys
// itself, so it needs no pre-existing cloud and never touches the shared fixture. (The tests that
// use ANYSCALE_TEST_SYSTEM_CLUSTER_CLOUD_ID run against a dedicated cloud that already exists.)
//
// The cloud is the all-in-one shape of examples/aws-vm-basic, without EFS: a VPC with three public
// subnets, an S3 gateway endpoint, a security group, two IAM roles, and a bucket, all spelled out
// as plain resources in testdata/system_cluster_aws_vm. They are not taken from the registry
// module, because terraform-plugin-testing rejects any state that contains a module, and a test
// that cannot read its state cannot run its post-test destroy.
//
// Steps:
//
//  1. Create the cloud and the system cluster; it reaches Running.
//  2. Drop the cluster from the configuration. The default destroy must leave it disabled and
//     Terminated, and a re-read after the revival wait (default 15 minutes, longer than the
//     reconciler's 10-minute cycle) must still find it off and Terminated.
//  3. Create it again with terminate_on_destroy = false.
//  4. Drop it again. It must still be Running and enabled; the check then turns it off, terminates
//     it and waits for Terminated, so the framework can delete the cloud.
//
// The framework then destroys everything and CheckDestroy confirms the cloud is gone.
//
// The run creates and bills real AWS resources. It needs the AWS credentials of the environment
// and refuses to start unless the Anyscale token authenticates against the organization named in
// ANYSCALE_TEST_ORG_NAME (the test skips when it is unset) and they belong to the account in
// ANYSCALE_TEST_AWS_ACCOUNT_ID, will
// last at least 3 hours, and the test binary's -timeout leaves at least 150 minutes: a timeout
// kills the binary without running any cleanup. Afterwards it lists, read-only, anything of the
// run that is still there and fails; it never deletes anything itself.
//
//	TF_ACC=1 ANYSCALE_TEST_REAL_INFRA=1 ANYSCALE_TEST_ORG_NAME=<org> \
//	  ANYSCALE_TEST_AWS_ACCOUNT_ID=<12 digits> ANYSCALE_TEST_AWS_REGION=us-west-2 \
//	  go test ./internal/acctest/ -run '^TestAccSystemClusterResource_RealInfraAWSVMCloud$' \
//	  -v -timeout 180m -count=1
func TestAccSystemClusterResource_RealInfraAWSVMCloud(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	SkipIfNoRealInfra(t)
	account := os.Getenv(awsTestAccountEnv)
	region := os.Getenv(awsTestRegionEnv)
	if account == "" || region == "" {
		t.Skipf("%s and %s must both be set: the test creates real AWS resources", awsTestAccountEnv, awsTestRegionEnv)
	}
	if strings.TrimSpace(os.Getenv("ANYSCALE_TEST_ORG_NAME")) == "" {
		t.Skip("ANYSCALE_TEST_ORG_NAME is not set: the test creates real Anyscale and AWS resources, so it must name the organization it runs against")
	}
	PreCheck(t)
	requireTestOrgName(t, "this test creates a real Anyscale cloud and the AWS resources behind it")

	if d, ok := t.Deadline(); !ok || time.Until(d) < 150*time.Minute {
		t.Fatal("run with -timeout 180m or more: a go test timeout kills the binary before any cleanup runs")
	}
	if got := awsCLI(t, "sts", "get-caller-identity", "--query", "Account", "--output", "text"); got != account {
		t.Fatalf("the AWS credentials belong to a different account than %s", awsTestAccountEnv)
	}
	if left := awsCredentialsRemaining(t); left >= 0 && left < 3*time.Hour {
		t.Fatalf("the AWS credentials expire in %s, want at least 3h", left.Round(time.Minute))
	}

	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("failed to get test client: %v", err)
	}
	cloudName := UniqueName(t, "sc-vm")
	runID := cloudName
	prefix := awsVMPrefix(cloudName)
	wait := systemClusterRevivalWait(t)

	var cloudID string
	// Registered before anything is created, so it runs last: after the framework's own destroy.
	t.Cleanup(func() { reportLeftovers(t, region, runID, prefix, cloudName) })

	// The flatmap state that terraform-plugin-testing checks addresses count instances as ".0".
	const addr = "anyscale_system_cluster.test.0"
	vars := func(clusters int, terminateOnDestroy bool) config.Variables {
		return config.Variables{
			"aws_region":           config.StringVariable(region),
			"cloud_name":           config.StringVariable(cloudName),
			"common_prefix":        config.StringVariable(prefix),
			"run_id":               config.StringVariable(runID),
			"system_cluster_count": config.IntegerVariable(clusters),
			"terminate_on_destroy": config.BoolVariable(terminateOnDestroy),
		}
	}
	dir := config.StaticDirectory(awsVMConfigDir)

	resource.Test(t, resource.TestCase{
		PreCheck:     func() { PreCheck(t) },
		CheckDestroy: testAccCheckCloudDestroy,
		Steps: []resource.TestStep{
			{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				ConfigDirectory:          dir,
				ConfigVariables:          vars(1, true),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrWith("anyscale_cloud.test", "id", func(v string) error {
						cloudID = v
						t.Logf("created Anyscale cloud %s (name %s)", v, cloudName)
						return nil
					}),
					resource.TestCheckResourceAttr(addr, "state", "Running"),
					resource.TestCheckResourceAttr(addr, "terminate_on_destroy", "true"),
				),
			},
			{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				ConfigDirectory:          dir,
				ConfigVariables:          vars(0, true),
				Check: func(*terraform.State) error {
					if err := checkSystemClusterOffAndTerminated(client, cloudID); err != nil {
						return fmt.Errorf("right after the default destroy: %w", err)
					}
					t.Logf("default destroy left the cluster off and Terminated; waiting %s for revival", wait)
					time.Sleep(wait)
					if err := checkSystemClusterOffAndTerminated(client, cloudID); err != nil {
						return fmt.Errorf("after waiting %s: %w", wait, err)
					}
					t.Logf("still off and Terminated after %s", wait)
					return nil
				},
			},
			{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				ConfigDirectory:          dir,
				ConfigVariables:          vars(1, false),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "state", "Running"),
					resource.TestCheckResourceAttr(addr, "terminate_on_destroy", "false"),
				),
			},
			{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				ConfigDirectory:          dir,
				ConfigVariables:          vars(0, false),
				Check: func(*terraform.State) error {
					// Whatever this step finds, the cluster must be stopped before the framework
					// deletes the cloud (a cloud delete against a running cluster is refused and
					// everything would leak), so the turn-off runs on every path and the
					// assertion error is returned afterwards.
					var assertErr error
					status, enabled, err := describeSystemClusterForTest(client, cloudID)
					switch {
					case err != nil:
						assertErr = err
					case status != "Running" || !enabled:
						assertErr = fmt.Errorf("after destroy with terminate_on_destroy = false the cluster is %q (enabled=%t), want Running and enabled", status, enabled)
					default:
						t.Log("terminate_on_destroy = false left the cluster Running and enabled; turning it off")
					}
					restoreSystemClusterOff(t, client, cloudID)
					deadline := time.Now().Add(10 * time.Minute)
					for {
						err := checkSystemClusterOffAndTerminated(client, cloudID)
						if err == nil {
							return assertErr
						}
						if time.Now().After(deadline) {
							stopErr := fmt.Errorf("cluster did not stop within 10m of the turn-off: %w", err)
							if assertErr != nil {
								return fmt.Errorf("%w; also: %w", assertErr, stopErr)
							}
							return stopErr
						}
						time.Sleep(15 * time.Second)
					}
				},
			},
		},
	})
}

// awsVMPrefix is the name prefix of every AWS resource of one run. S3 bucket names cannot end in
// a hyphen, so the config trims the trailing "-" for the bucket.
func awsVMPrefix(cloudName string) string {
	return "tfsc-" + strings.TrimPrefix(cloudName, "tfacc-sc-vm-") + "-"
}

// awsCLI runs the AWS CLI with the environment's credentials and returns trimmed stdout. Output
// is never logged on success, so nothing sensitive reaches the test log.
func awsCLI(t *testing.T, args ...string) string {
	t.Helper()
	out, err := awsCLIOutput(args...)
	if err != nil {
		t.Fatalf("aws %s: %v", args[0]+" "+args[1], err)
	}
	return out
}

func awsCLIOutput(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	b, err := exec.CommandContext(ctx, "aws", args...).Output()
	return strings.TrimSpace(string(b)), err
}

// awsCredentialsRemaining reads only the expiry of the current credentials. It returns -1 when
// they do not expire (static keys).
func awsCredentialsRemaining(t *testing.T) time.Duration {
	t.Helper()
	out, err := awsCLIOutput("configure", "export-credentials", "--format", "process")
	if err != nil {
		t.Fatalf("aws configure export-credentials failed: %v", err)
	}
	var c struct {
		Expiration string `json:"Expiration"`
	}
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		t.Fatalf("cannot read the credentials expiry: %v", err)
	}
	if c.Expiration == "" {
		return -1
	}
	exp, err := time.Parse(time.RFC3339, c.Expiration)
	if err != nil {
		t.Fatalf("cannot parse the credentials expiry: %v", err)
	}
	return time.Until(exp)
}

// reportLeftovers lists, without the test's state and without deleting anything, what of this run
// still exists, logs the IDs, and fails the test if there is any. Regional resources are found by
// the run tag, IAM (global) by the run's name prefix, and the Anyscale cloud by name. A class that
// cannot be checked is reported as a failure too: the scan never claims "nothing remains" for
// something it did not look at.
func reportLeftovers(t *testing.T, region, runID, prefix, cloudName string) {
	t.Helper()
	cloudsByName := func() ([]string, error) {
		client, err := GetTestClient()
		if err != nil {
			return nil, err
		}
		rows, err := listAllTestClouds(context.Background(), client)
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, r := range rows {
			if r.Name == cloudName {
				ids = append(ids, r.ID)
			}
		}
		return ids, nil
	}
	left := findLeftovers(awsCLIOutput, cloudsByName, region, runID, prefix, cloudName)
	if len(left) == 0 {
		t.Logf("leftover check: nothing of run %s remains (tag, IAM prefix %s, instances, Anyscale cloud)", runID, prefix)
		return
	}
	t.Errorf("LEAKED real resources of run %s (account %s, region %s), or a lookup that could not be completed; nothing was deleted. Report these and clean up by approval:\n  %s",
		runID, os.Getenv(awsTestAccountEnv), region, strings.Join(left, "\n  "))
}

// awsRunner runs one AWS CLI command and returns trimmed stdout. A failed command returns an
// *exec.ExitError whose Stderr holds the CLI's message.
type awsRunner func(args ...string) (string, error)

// awsErrorHas reports whether a failed AWS CLI call printed the given error code.
func awsErrorHas(err error, code string) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && strings.Contains(string(ee.Stderr), code)
}

// findLeftovers returns one line per leftover resource and per lookup that could not be completed.
func findLeftovers(run awsRunner, cloudsByName func() ([]string, error), region, runID, prefix, cloudName string) []string {
	var left []string
	add := func(kind, out string, err error) {
		if err != nil {
			left = append(left, fmt.Sprintf("%s: lookup failed (%v): check by hand", kind, err))
			return
		}
		for _, f := range strings.Fields(out) {
			left = append(left, kind+" "+f)
		}
	}
	q := func(kind string, args ...string) {
		out, err := run(args...)
		add(kind, out, err)
	}

	// The tagging API lags behind deletes: a deleted VPC endpoint was still listed more than five
	// minutes after it was gone, in two runs. So a tagged VPC endpoint counts as gone only when
	// describing it says InvalidVpcEndpointId.NotFound or reports it deleted; any other describe
	// error is a failed lookup. Every other tagged ARN is reported as listed.
	tagged, terr := run("resourcegroupstaggingapi", "get-resources", "--region", region,
		"--tag-filters", "Key=tfacc-run,Values="+runID, "--query", "ResourceTagMappingList[].ResourceARN", "--output", "text")
	if terr != nil {
		add("tagged", "", terr)
	}
	for _, arn := range strings.Fields(tagged) {
		if i := strings.Index(arn, ":vpc-endpoint/"); i >= 0 {
			id := arn[i+len(":vpc-endpoint/"):]
			out, err := run("ec2", "describe-vpc-endpoints", "--region", region, "--vpc-endpoint-ids", id,
				"--query", "VpcEndpoints[?State!='deleted'].VpcEndpointId", "--output", "text")
			switch {
			case err == nil && out == "":
				continue // reported deleted: the tag listing is stale
			case err != nil && awsErrorHas(err, "InvalidVpcEndpointId.NotFound"):
				continue // gone: the tag listing is stale
			case err != nil:
				left = append(left, fmt.Sprintf("vpc-endpoint %s: lookup failed (%v): check by hand", id, err))
				continue
			}
		}
		left = append(left, "tagged "+arn)
	}

	q("iam-role", "iam", "list-roles", "--query", fmt.Sprintf("Roles[?starts_with(RoleName,'%s')].RoleName", prefix), "--output", "text")
	q("iam-policy", "iam", "list-policies", "--scope", "Local", "--query", fmt.Sprintf("Policies[?starts_with(PolicyName,'%s')].Arn", prefix), "--output", "text")
	q("iam-instance-profile", "iam", "list-instance-profiles", "--query", fmt.Sprintf("InstanceProfiles[?starts_with(InstanceProfileName,'%s')].InstanceProfileName", prefix), "--output", "text")

	// Cluster instances are tagged by Anyscale, not by the run, so look in the run's VPC.
	vpcs, err := run("ec2", "describe-vpcs", "--region", region, "--filters", "Name=tag:tfacc-run,Values="+runID, "--query", "Vpcs[].VpcId", "--output", "text")
	if err != nil {
		add("vpcs (needed to look for cluster instances)", "", err)
	}
	for _, v := range strings.Fields(vpcs) {
		q("ec2-instance (not terminated) in "+v, "ec2", "describe-instances", "--region", region,
			"--filters", "Name=vpc-id,Values="+v, "Name=instance-state-name,Values=pending,running,stopping,stopped,shutting-down",
			"--query", "Reservations[].Instances[].InstanceId", "--output", "text")
	}

	ids, err := cloudsByName()
	if err != nil {
		add("anyscale cloud", "", err)
	}
	for _, id := range ids {
		left = append(left, "anyscale-cloud "+id+" (name "+cloudName+")")
	}
	return left
}
