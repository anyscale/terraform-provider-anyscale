package acctest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"testing"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
)

// TestAccRuntimeEnvPackageResource_ProjectIDPresignContract is a read-only contract check against
// the real API. The presigned-URL endpoint only mints a URL and creates nothing. It asks twice for
// the same RUNTIME_ENV_PACKAGES object in the pinned test cloud, READ: once without project_id and
// once with a project of the test organization, and requires a URL both times. It logs each
// response's URL path (never the host or query, which carries signatures) and file_exists, so
// the job log shows whether the project folder appears in the path (a cloud whose bucket is
// organized by project) or the path is identical (project_id ignored).
func TestAccRuntimeEnvPackageResource_ProjectIDPresignContract(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	PreCheck(t)

	cloud := pinnedVMCloud(t)
	client, err := GetTestClient()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	projects, err := provider.PaginatedRequest(ctx, client, "/api/v2/projects/", url.Values{"parent_cloud_id": {cloud.ID}},
		func(body []byte) ([]string, *string, error) {
			var page struct {
				Results []struct {
					ID string `json:"id"`
				} `json:"results"`
				Metadata struct {
					NextPagingToken *string `json:"next_paging_token"`
				} `json:"metadata"`
			}
			if err := json.Unmarshal(body, &page); err != nil {
				return nil, nil, fmt.Errorf("parse projects page: %w", err)
			}
			ids := make([]string, 0, len(page.Results))
			for _, r := range page.Results {
				ids = append(ids, r.ID)
			}
			return ids, page.Metadata.NextPagingToken, nil
		})
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	if len(projects) == 0 {
		t.Skip("SKIP(no-evidence): the pinned cloud has no project to send as project_id")
	}
	projectID := projects[0]

	const fileName = "tfacc-gate1-probe-project.zip"
	for _, c := range []struct{ label, project string }{{"without project_id", ""}, {"with project_id", projectID}} {
		info, err := provider.RequestRuntimeEnvPackageURL(ctx, client, cloud.ID, "", c.project, fileName, provider.CloudDataBucketRead)
		if err != nil {
			t.Fatalf("READ %s: %v", c.label, err)
		}
		if info.URL == "" {
			t.Fatalf("READ %s: response carries no url", c.label)
		}
		path := "unparseable"
		if u, perr := url.Parse(info.URL); perr == nil {
			path = u.Path
		}
		t.Logf("READ %s: url path %q, bucket_path %q, file_exists %t", c.label, path, info.BucketPath, info.FileExists)
	}
}
