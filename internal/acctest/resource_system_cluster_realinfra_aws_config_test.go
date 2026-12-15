package acctest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestSystemClusterAWSVMConfigIsSafe guards the throwaway AWS configuration of
// TestAccSystemClusterResource_RealInfraAWSVMCloud. It is a plain test, so it runs in the unit job
// without credentials. The rules exist because that test creates real, billed AWS resources:
//   - No module: terraform-plugin-testing cannot read state that contains one, so its post-test
//     destroy would not run and everything would leak.
//   - Every AWS resource is found again without state: the provider tags all of them with
//     tfacc-run, and every named resource derives its name from the run's prefix.
//   - Every AWS resource type is classified here, so adding one forces a look at how it is tagged
//     and named.
func TestSystemClusterAWSVMConfigIsSafe(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(awsVMConfigDir, "*.tf"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no .tf files in %s: %v", awsVMConfigDir, err)
	}
	var all strings.Builder
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(b)
		all.WriteString("\n")
	}
	for _, problem := range awsVMConfigProblems(all.String()) {
		t.Error(problem)
	}
}

// Types whose name must derive from var.common_prefix (as name, bucket or a Name tag).
var awsNamedTypes = map[string]bool{
	"aws_vpc": true, "aws_subnet": true, "aws_internet_gateway": true, "aws_route_table": true,
	"aws_vpc_endpoint": true, "aws_security_group": true, "aws_s3_bucket": true,
	"aws_iam_role": true, "aws_iam_policy": true, "aws_iam_instance_profile": true,
}

// Types with no name of their own: they belong to a named resource, which carries the prefix.
var awsAttachedTypes = map[string]bool{
	"aws_route": true, "aws_route_table_association": true, "aws_security_group_rule": true,
	"aws_s3_bucket_server_side_encryption_configuration": true, "aws_s3_bucket_cors_configuration": true,
	"aws_s3_bucket_public_access_block": true, "aws_s3_bucket_policy": true,
	"aws_iam_role_policy_attachment": true,
}

var resourceBlock = regexp.MustCompile(`(?m)^resource "(aws_[a-z0-9_]+)" "([a-z0-9_]+)" \{`)

// awsVMConfigProblems returns every rule the configuration breaks.
func awsVMConfigProblems(src string) []string {
	var problems []string
	if regexp.MustCompile(`(?m)^\s*module\s+"`).MatchString(src) {
		problems = append(problems, `the configuration contains a module "..." block: terraform-plugin-testing cannot read state with modules, so its post-test destroy would not run`)
	}
	if !regexp.MustCompile(`default_tags\s*\{[^}]*tfacc-run\s*=\s*var\.run_id`).MatchString(src) {
		problems = append(problems, "the aws provider must set default_tags with tfacc-run = var.run_id so a leak can be found without state")
	}
	idx := resourceBlock.FindAllStringSubmatchIndex(src, -1)
	if len(idx) == 0 {
		return append(problems, "no aws_* resources found")
	}
	for i, m := range idx {
		end := len(src)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		typ, name := src[m[2]:m[3]], src[m[4]:m[5]]
		block := src[m[0]:end]
		switch {
		case awsNamedTypes[typ]:
			if !strings.Contains(block, "var.common_prefix") {
				problems = append(problems, typ+"."+name+" is not named from var.common_prefix: it could not be found without state")
			}
		case awsAttachedTypes[typ]:
		default:
			problems = append(problems, typ+"."+name+": unclassified AWS resource type. Add it to awsNamedTypes (and name it from var.common_prefix) or awsAttachedTypes")
		}
	}
	return problems
}

func TestSystemClusterAWSVMConfigGuardCatchesUnsafeResources(t *testing.T) {
	good := `provider "aws" {
  default_tags {
    tags = { tfacc-run = var.run_id }
  }
}
resource "aws_vpc" "a" {
  tags = { Name = var.common_prefix }
}
`
	if p := awsVMConfigProblems(good); len(p) != 0 {
		t.Fatalf("the guard rejected a safe configuration: %v", p)
	}
	for name, src := range map[string]string{
		"untagged provider": strings.Replace(good, "tfacc-run", "other", 1),
		"unprefixed name":   good + "resource \"aws_security_group\" \"x\" {\n  name = \"fixed\"\n}\n",
		"unclassified type": good + "resource \"aws_instance\" \"x\" {\n  tags = { Name = var.common_prefix }\n}\n",
		"module block":      good + "module \"m\" {\n  source = \"x\"\n}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if len(awsVMConfigProblems(src)) == 0 {
				t.Errorf("the guard accepted an unsafe configuration")
			}
		})
	}
}
