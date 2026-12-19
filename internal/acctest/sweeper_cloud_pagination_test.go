package acctest

import "testing"

// TestListAllCloudsForSweep_MultiPage proves listAllCloudsForSweep actually
// follows next_paging_token across pages instead of silently truncating to
// page one - a truncation bug here would not error, it would just make the
// sweeper blind to leaked clouds on later pages (project and service already
// have this same guard test; cloud did not).
func TestListAllCloudsForSweep_MultiPage(t *testing.T) {
	assertTwoPageSweepList(t, cloudsListPath,
		[]sweepableCloudResult{{ID: "cld_1", Name: "tfacc-cloud-one", CreatedAt: "2020-01-01T00:00:00Z"}},
		[]sweepableCloudResult{{ID: "cld_2", Name: "tfacc-cloud-two", CreatedAt: "2020-01-01T00:00:00Z"}},
		listAllCloudsForSweep,
	)
}
