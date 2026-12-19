package acctest

import "testing"

// TestListAllCloudsForSweep_MultiPage proves listAllCloudsForSweep actually
// follows next_paging_token across pages instead of silently truncating to
// page one - a truncation bug here would not error, it would just make the
// sweeper blind to leaked clouds on later pages (project and service already
// have this same guard test; cloud did not).
func TestListAllCloudsForSweep_MultiPage(t *testing.T) {
	assertTwoPageSweepList(t, "/api/v2/clouds/",
		`{"results":[{"id":"cld_1","name":"tfacc-cloud-one","created_at":"2020-01-01T00:00:00Z"}],"metadata":{"next_paging_token":"page2"}}`,
		`{"results":[{"id":"cld_2","name":"tfacc-cloud-two","created_at":"2020-01-01T00:00:00Z"}],"metadata":{"next_paging_token":null}}`,
		[2]string{"cld_1", "cld_2"},
		func(c sweepableCloudResult) string { return c.ID },
		listAllCloudsForSweep,
	)
}
