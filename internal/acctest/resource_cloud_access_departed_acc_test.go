package acctest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// These tests drive the real Terraform CLI against the converted-org mock's
// unconverted responses. They cover a declared member who has left the
// organization: revokes run only when every check proves the departure, and
// every other answer fails closed and skips every revoke.

const (
	caDepAlice = "alice@example.com"
	caDepBob   = "bob@example.com"
	caDepCarol = "carol@example.com"
	caDepDave  = "dave@example.com"
)

type caDepRecorder struct {
	mu        sync.Mutex
	reqs      []string
	intercept func(w http.ResponseWriter, r *http.Request) bool
	url       string
}

func newCADepRecorder(t *testing.T, target string) *caDepRecorder {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	p := httputil.NewSingleHostReverseProxy(u)
	g := &caDepRecorder{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.reqs = append(g.reqs, r.Method+" "+r.URL.RequestURI())
		ic := g.intercept
		g.mu.Unlock()
		if ic != nil && ic(w, r) {
			return
		}
		p.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	g.url = s.URL
	return g
}

func (g *caDepRecorder) setIntercept(f func(w http.ResponseWriter, r *http.Request) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.intercept = f
}

// take returns (all, writes). The cloud member search is a POST but a read.
func (g *caDepRecorder) take() (all, writes []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	all, g.reqs = g.reqs, nil
	for _, r := range all {
		if !strings.HasPrefix(r, "GET ") && !strings.Contains(r, "/collaborators/users/search") {
			writes = append(writes, r)
		}
	}
	return
}

type caDepResult struct {
	ok      bool
	actions []string
	errs    []string
	warns   []string
	reqs    []string
	writes  []string
}

func caDepFold(s string) string { return strings.Join(strings.Fields(s), " ") }

func (r caDepResult) has(list []string, want string) bool {
	w := caDepFold(want)
	for _, s := range list {
		if strings.Contains(caDepFold(s), w) {
			return true
		}
	}
	return false
}

func (r caDepResult) revoked() bool {
	for _, w := range r.writes {
		if strings.HasPrefix(w, "DELETE ") {
			return true
		}
	}
	return false
}

type caDepWorkspace struct {
	t       *testing.T
	m       *cloudAccessConvertedMock
	rec     *caDepRecorder
	workDir string
	run     func(args ...string) ([]tfApplyJSONLine, string, error)
	rewrite func(string)
	prov    string
}

func newCADepWorkspace(t *testing.T, cfg string) *caDepWorkspace {
	t.Helper()
	m := newCloudAccessConvertedMock(t)
	rec := newCADepRecorder(t, m.server.URL)
	prov := fmt.Sprintf("provider \"anyscale\" {\n  api_url = %q\n  token = \"fake-token\"\n}\n", rec.url)
	binDir := buildProviderBinaryForCLICheck(t)
	workDir, cliConfig := writeCLIWorkspace(t, binDir, prov+cfg)
	w := &caDepWorkspace{t: t, m: m, rec: rec, workDir: workDir, prov: prov}
	w.run = func(args ...string) ([]tfApplyJSONLine, string, error) {
		out, err := runTerraformCLI(workDir, cliConfig, args...)
		return parseTFJSONLines(out), string(out), err
	}
	w.rewrite = func(next string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(workDir, "main.tf"), []byte(cliWorkspacePreamble+prov+next), 0o600); err != nil {
			t.Fatalf("rewriting main.tf: %v", err)
		}
	}
	return w
}

func (w *caDepWorkspace) config(cfg string) { w.rewrite(cfg) }

func (w *caDepWorkspace) do(label string, args ...string) caDepResult {
	w.t.Helper()
	w.rec.take()
	_, out, err := w.run(append(args, "-json", "-no-color")...)
	res := caDepResult{ok: err == nil}
	for _, raw := range strings.Split(out, "\n") {
		var l struct {
			Type       string `json:"type"`
			Message    string `json:"@message"`
			Diagnostic struct{ Severity, Summary, Detail string }
			Change     struct {
				Resource struct{ Addr string }
				Action   string
			}
		}
		if json.Unmarshal([]byte(strings.TrimSpace(raw)), &l) != nil {
			continue
		}
		switch l.Type {
		case "planned_change":
			res.actions = append(res.actions, l.Change.Resource.Addr+":"+l.Change.Action)
		case "diagnostic":
			d := caDepFold(l.Diagnostic.Summary + " | " + l.Diagnostic.Detail)
			if strings.Contains(d, "development overrides") {
				continue
			}
			if l.Diagnostic.Severity == "error" {
				res.errs = append(res.errs, d)
			} else {
				res.warns = append(res.warns, d)
			}
		}
	}
	res.reqs, res.writes = w.rec.take()
	w.t.Logf("[%s] ok=%v actions=%v writes=%v reqs=%d", label, res.ok, res.actions, res.writes, len(res.reqs))
	for _, e := range res.errs {
		w.t.Logf("  ERROR %s", e)
	}
	for _, e := range res.warns {
		w.t.Logf("  WARN %s", e)
	}
	return res
}

func (w *caDepWorkspace) want(cond bool, msg string) {
	w.t.Helper()
	if !cond {
		w.t.Errorf("UNEXPECTED: want %s", msg)
	}
}

func (w *caDepWorkspace) apply(label string) caDepResult {
	w.t.Helper()
	r := w.do(label, "apply", "-auto-approve")
	w.want(r.ok, label)
	return r
}

func (w *caDepWorkspace) setup(cfg string) {
	w.t.Helper()
	w.config(cfg)
	w.apply("setup")
}

func (w *caDepWorkspace) refreshExisting() {
	w.t.Helper()
	r := w.apply("second apply while everyone is present")
	w.want(len(r.writes) == 0, "a no-change apply writes nothing")
}

func (w *caDepWorkspace) ungranted() []map[string]any {
	w.t.Helper()
	values := pmStateValues(w.t, w.run, "anyscale_cloud_access.test")
	raw, ok := values["ungranted_members"].([]any)
	if !ok {
		w.t.Fatalf("ungranted_members is not a list: %#v", values["ungranted_members"])
	}
	out := make([]map[string]any, 0, len(raw))
	for _, e := range raw {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func (w *caDepWorkspace) unmanaged() []map[string]any {
	w.t.Helper()
	values := pmStateValues(w.t, w.run, "anyscale_cloud_access.test")
	raw, ok := values["unmanaged_grants"].([]any)
	if !ok {
		w.t.Fatalf("unmanaged_grants is not a list: %#v", values["unmanaged_grants"])
	}
	out := make([]map[string]any, 0, len(raw))
	for _, e := range raw {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func (w *caDepWorkspace) ungrantedReason(email string) (string, bool) {
	w.t.Helper()
	for _, e := range w.ungranted() {
		if fmt.Sprint(e["email"]) == email {
			return fmt.Sprint(e["reason"]), true
		}
	}
	return "", false
}

func caDepAddOrgMember(m *cloudAccessConvertedMock, email, identityID, userID string) {
	m.inner.mu.Lock()
	defer m.inner.mu.Unlock()
	m.inner.orgMembers[email] = struct{ identityID, userID string }{identityID, userID}
}

func caDepLeave(m *cloudAccessConvertedMock, email string) {
	m.inner.mu.Lock()
	defer m.inner.mu.Unlock()
	delete(m.inner.members, email)
	delete(m.inner.orgMembers, email)
	for _, pc := range m.inner.projectCollaborators {
		delete(pc, email)
	}
}

// caDepRemoveOrgMemberOnly removes someone from the organization lookup while
// leaving their cloud member row in place, so check 3 (still in the cloud's
// member list) is the only check that can catch it.
func caDepRemoveOrgMemberOnly(m *cloudAccessConvertedMock, email string) {
	m.inner.mu.Lock()
	defer m.inner.mu.Unlock()
	delete(m.inner.orgMembers, email)
}

func (m *cloudAccessConvertedMock) memberUserID(email string) string {
	m.inner.mu.Lock()
	defer m.inner.mu.Unlock()
	if mem, ok := m.inner.members[email]; ok {
		return fmt.Sprint(mem["user_id"])
	}
	return ""
}

func (m *cloudAccessConvertedMock) hasMember(email string) bool {
	m.inner.mu.Lock()
	defer m.inner.mu.Unlock()
	_, ok := m.inner.members[email]
	return ok
}

func caDepInterceptByID(status int) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		const p = "/api/v2/organization_collaborators/"
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, p) {
			return false
		}
		id := strings.TrimPrefix(r.URL.Path, p)
		if id == "" {
			return false
		}
		if status == http.StatusOK {
			writeMockJSON(w, http.StatusOK, map[string]any{"result": map[string]any{
				"id": "ide_changed", "user_id": id, "email": "bob.new@example.com",
				"base_role": "collaborator", "additional_roles": []string{},
			}})
			return true
		}
		writeMockFail(w, status, fmt.Sprintf("user lookup failed with status %d", status))
		return true
	}
}

func caDepInterceptEmailLookupFor(needle string, status int) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/organization_collaborators/" {
			return false
		}
		if !strings.Contains(r.URL.RawQuery, needle) {
			return false
		}
		writeMockFail(w, status, "member search failed")
		return true
	}
}

func caDepInterceptEmailLookupRaw(needle string, status int, body string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/organization_collaborators/" {
			return false
		}
		if !strings.Contains(r.URL.RawQuery, needle) {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return true
	}
}

func caDepPendingInvitationFor(needle string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/organization_invitations/" {
			return false
		}
		if !strings.Contains(r.URL.RawQuery, needle) {
			return false
		}
		writeMockJSON(w, http.StatusOK, map[string]any{
			"results": []map[string]any{{
				"id": "inv_pending_bob", "email": caDepBob, "status": "pending", "expires_at": "2099-01-01T00:00:00Z",
			}},
			"metadata": map[string]any{"next_paging_token": nil},
		})
		return true
	}
}

// caDepInterceptRolesWithdrawingBaseRoles answers the cloud roles read without
// a base role for the named members, as if their roles could not be read.
func caDepInterceptRolesWithdrawingBaseRoles(m *cloudAccessConvertedMock, withdraw map[string]bool) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/collaborators/roles") {
			return false
		}
		m.inner.mu.Lock()
		results := make([]map[string]any, 0, len(m.inner.members))
		for email, mem := range m.inner.members {
			base := []string{fmt.Sprint(mem["permission_level"])}
			if withdraw[email] {
				base = []string{}
			}
			results = append(results, map[string]any{
				"user_id":    mem["user_id"],
				"base_roles": base,
				"deny_roles": []string{},
			})
		}
		m.inner.mu.Unlock()
		writeMockJSON(w, http.StatusOK, map[string]any{
			"results":  results,
			"metadata": map[string]any{"next_paging_token": nil},
		})
		return true
	}
}

func caDepOwner(hcl, email string) string {
	i := strings.Index(hcl, email)
	if i < 0 {
		return hcl
	}
	return hcl[:i] + strings.Replace(hcl[i:], `"writer"`, `"owner"`, 1)
}

type caDepMemberDecl struct {
	BaseRole string
	Projects map[string]string
}

func caDepResourceHCL(allowEmpty bool, members map[string]caDepMemberDecl) string {
	emails := make([]string, 0, len(members))
	for e := range members {
		emails = append(emails, e)
	}
	sort.Strings(emails)
	var b strings.Builder
	for _, e := range emails {
		m := members[e]
		fmt.Fprintf(&b, "    %q = {\n      base_role = %q\n", e, m.BaseRole)
		if len(m.Projects) > 0 {
			b.WriteString("      projects = {\n")
			pids := make([]string, 0, len(m.Projects))
			for pid := range m.Projects {
				pids = append(pids, pid)
			}
			sort.Strings(pids)
			for _, pid := range pids {
				fmt.Fprintf(&b, "        %q = %q\n", pid, m.Projects[pid])
			}
			b.WriteString("      }\n")
		}
		b.WriteString("    }\n")
	}
	allow := ""
	if allowEmpty {
		allow = "  allow_empty_member_set = true\n"
	}
	return fmt.Sprintf(`
resource "anyscale_cloud_access" "test" {
  cloud_id = %[1]q
%[2]s
  member = {
%[3]s  }
}
`, cloudAccessConvertedCloud, allow, b.String())
}

// State-file helpers for private-state tests. Terraform stores the resource's
// provider private state as base64 of the framework's map[string][]byte JSON,
// with each value base64 of that key's JSON bytes.

func caDepPrivateOuter(t *testing.T, workDir string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(workDir, "terraform.tfstate"))
	if err != nil {
		t.Fatalf("reading state: %v", err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("parsing state: %v", err)
	}
	resources, _ := state["resources"].([]any)
	for _, r := range resources {
		rm, _ := r.(map[string]any)
		if rm["type"] != "anyscale_cloud_access" || rm["name"] != "test" {
			continue
		}
		instances, _ := rm["instances"].([]any)
		if len(instances) == 0 {
			t.Fatalf("resource has no instances")
		}
		inst, _ := instances[0].(map[string]any)
		priv, _ := inst["private"].(string)
		if priv == "" {
			return map[string]string{}
		}
		decoded, err := base64.StdEncoding.DecodeString(priv)
		if err != nil {
			t.Fatalf("decoding state private: %v", err)
		}
		var outer map[string]string
		if err := json.Unmarshal(decoded, &outer); err != nil {
			t.Fatalf("parsing state private %q: %v", decoded, err)
		}
		return outer
	}
	t.Fatalf("no anyscale_cloud_access.test resource in state")
	return nil
}

func caDepWritePrivateOuter(t *testing.T, workDir string, outer map[string]string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(workDir, "terraform.tfstate"))
	if err != nil {
		t.Fatalf("reading state: %v", err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("parsing state: %v", err)
	}
	resources, _ := state["resources"].([]any)
	found := false
	for _, r := range resources {
		rm, _ := r.(map[string]any)
		if rm["type"] != "anyscale_cloud_access" || rm["name"] != "test" {
			continue
		}
		instances, _ := rm["instances"].([]any)
		inst, _ := instances[0].(map[string]any)
		encoded, err := json.Marshal(outer)
		if err != nil {
			t.Fatalf("encoding private: %v", err)
		}
		inst["private"] = base64.StdEncoding.EncodeToString(encoded)
		found = true
	}
	if !found {
		t.Fatalf("no anyscale_cloud_access.test resource in state")
	}
	out, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encoding state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "terraform.tfstate"), out, 0o600); err != nil {
		t.Fatalf("writing state: %v", err)
	}
}

func caDepRecordedUserIDs(t *testing.T, workDir string) map[string]string {
	t.Helper()
	outer := caDepPrivateOuter(t, workDir)
	payload, ok := outer["member_user_ids"]
	if !ok || payload == "" {
		return map[string]string{}
	}
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatalf("decoding member_user_ids: %v", err)
	}
	var ids map[string]string
	if err := json.Unmarshal(raw, &ids); err != nil {
		t.Fatalf("parsing member_user_ids %q: %v", raw, err)
	}
	return ids
}

func caDepSetRawUserIDs(t *testing.T, workDir string, rawIDJSON string) {
	t.Helper()
	outer := caDepPrivateOuter(t, workDir)
	outer["member_user_ids"] = base64.StdEncoding.EncodeToString([]byte(rawIDJSON))
	caDepWritePrivateOuter(t, workDir, outer)
}

func caDepSetupDeparted(t *testing.T, initial string) *caDepWorkspace {
	t.Helper()
	w := newCADepWorkspace(t, initial)
	w.apply("setup")
	w.refreshExisting()
	return w
}

// A departed person is recorded in ungranted_members as no longer a member,
// no grant is attempted, and the revokes run. The remaining entry still shows
// a diff until it is deleted; deleting it leaves a clean plan.
func TestAccCloudAccessResource_DepartedMemberRevokesAndCleansUp(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	initial := cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol)
	w := caDepSetupDeparted(t, initial)

	caDepLeave(w.m, caDepBob)
	// A refresh after they leave must add the visible people and keep bob's
	// recorded user ID, never remove it.
	r := w.do("refresh-only after bob left", "apply", "-auto-approve", "-refresh-only")
	w.want(r.ok && len(r.writes) == 0, "refresh-only makes no writes")
	ids := caDepRecordedUserIDs(t, w.workDir)
	w.want(ids[caDepBob] == "usr_mock_bob", "Read keeps bob's recorded user ID after bob left")
	w.want(ids[caDepAlice] != "" && ids[caDepCarol] != "", "Read records visible user IDs")

	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	r = w.apply("apply: bob departed and declared, carol undeclared")
	w.want(r.revoked(), "carol revoked")
	w.want(!w.m.hasMember(caDepCarol), "carol is no longer on the cloud")
	w.want(r.has(r.warns, "no longer members of the organization"), "warning names the departed member")
	w.want(r.has(r.warns, caDepBob), "warning names bob")
	w.want(r.has(r.warns, "Delete their entries from member so the next plan shows no changes"), "warning gives today's delete advice")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && strings.Contains(reason, "no longer a member of the organization"), "bob recorded as departed")
	w.want(len(w.unmanaged()) == 0, "no unmanaged grants when only a departure was reported")

	r = w.do("plan after apply", "plan")
	w.want(r.ok && r.has(r.actions, "anyscale_cloud_access.test:update"), "still plans an update until the entry is deleted")

	w.config(cloudAccessConvertedHCL(false, caDepAlice))
	r = w.apply("entry deleted")
	w.want(len(r.writes) == 0, "deleting the departed entry writes nothing")
	r = w.do("plan clean", "plan")
	w.want(r.ok && len(r.actions) == 0, "clean plan")
}

// The user ID recorded by Create - with no refresh between create and leave -
// is enough to prove the departure.
func TestAccCloudAccessResource_DepartedRightAfterCreateNoRefresh(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := newCADepWorkspace(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	w.apply("setup")
	caDepLeave(w.m, caDepBob)

	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	r := w.apply("apply: bob departed, carol undeclared")
	w.want(r.revoked(), "carol revoked")
	w.want(!w.m.hasMember(caDepCarol), "carol is gone")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && strings.Contains(reason, "no longer a member of the organization"), "bob recorded as departed")
}

func caDepNotProvenApply(t *testing.T, intercept func(http.ResponseWriter, *http.Request) bool) (*caDepWorkspace, caDepResult) {
	t.Helper()
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	caDepLeave(w.m, caDepBob)
	w.rec.setIntercept(intercept)
	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	r := w.apply("apply: departure not proven")
	w.want(!r.revoked(), "no revoke")
	w.want(w.m.hasMember(caDepCarol), "carol keeps access")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && !strings.Contains(reason, "no longer a member of the organization"), "bob not recorded as departed")
	return w, r
}

func TestAccCloudAccessResource_DepartedEmailChangedByID200SkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w, r := caDepNotProvenApply(t, caDepInterceptByID(http.StatusOK))
	for _, s := range []string{caDepBob, "still an organization member", "If their email changed"} {
		w.want(r.has(r.warns, s), "warning contains "+s)
	}
}

func TestAccCloudAccessResource_DepartedByIDForbiddenSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w, r := caDepNotProvenApply(t, caDepInterceptByID(http.StatusForbidden))
	for _, s := range []string{caDepBob, "could not check whether these members left", "user lookup failed with status 403"} {
		w.want(r.has(r.warns, s), "warning contains "+s)
	}
	if r.has(r.warns, "If their email changed") {
		t.Error("a failed lookup must not suggest a changed email")
	}
}

func TestAccCloudAccessResource_DepartedByIDServerErrorSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w, r := caDepNotProvenApply(t, caDepInterceptByID(http.StatusInternalServerError))
	for _, s := range []string{caDepBob, "could not check whether these members left", "user lookup failed with status 500"} {
		w.want(r.has(r.warns, s), "warning contains "+s)
	}
	if r.has(r.warns, "If their email changed") {
		t.Error("a failed lookup must not suggest a changed email")
	}
}

// Check 3: the by-ID read answers 404 (the org lookup no longer has the
// person), but the recorded ID and email are still in the cloud's member list,
// so the departure is not proven and revokes are skipped.
func TestAccCloudAccessResource_DepartedStillInCloudMemberListSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	caDepRemoveOrgMemberOnly(w.m, caDepBob)
	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	r := w.apply("apply: bob still in the cloud's member list")
	w.want(!r.revoked(), "no revoke")
	w.want(w.m.hasMember(caDepCarol), "carol keeps access")
	w.want(r.has(r.warns, caDepBob), "warning names bob")
	w.want(r.has(r.warns, "still in the cloud's member list"), "warning names the cloud member list")
	w.want(r.has(r.warns, "If their email changed"), "still-member warning suggests checking the email")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && !strings.Contains(reason, "no longer a member of the organization"), "bob not recorded as departed")
}

// Check 3 matches the email as well as the recorded user ID. When the cloud's
// member list holds bob's email under a different user ID, and the by-ID
// lookup answers 404, the departure is not proven and revokes are skipped.
// Refresh is disabled so the recorded ID stays the one from setup; a refresh
// would record the cloud row's user ID and check 3 would match on ID too.
func TestAccCloudAccessResource_DepartedStillInCloudListUnderDifferentUserIDSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	caDepLeave(w.m, caDepBob)
	w.m.inner.mu.Lock()
	w.m.inner.members[caDepBob] = map[string]any{
		"email":            caDepBob,
		"user_id":          "usr_mock_bob_other",
		"permission_level": "writer",
		"deny_roles":       []string{},
	}
	w.m.inner.mu.Unlock()
	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	r := w.do("apply without refresh: bob's email remains on the cloud under another user ID", "apply", "-auto-approve", "-refresh=false")
	w.want(r.ok, "apply with refresh disabled")
	w.want(!r.revoked(), "no revoke")
	w.want(w.m.hasMember(caDepCarol), "carol keeps access")
	w.want(r.has(r.warns, caDepBob), "warning names bob")
	w.want(r.has(r.warns, "still in the cloud's member list"), "warning names the cloud member list")
	w.want(r.has(r.warns, "If their email changed"), "still-member warning suggests checking the email")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && !strings.Contains(reason, "no longer a member of the organization"), "bob not recorded as departed")
}

// A mistyped email has no recorded user ID, so it is never accepted as a
// departure: the real member it replaced keeps access.
func TestAccCloudAccessResource_MistypedEmailSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	w.config(cloudAccessConvertedHCL(false, caDepAlice, "bbo@example.com"))
	r := w.apply("apply typo")
	w.want(!r.revoked(), "no revoke")
	w.want(w.m.hasMember(caDepBob), "bob keeps access")
	w.want(r.has(r.warns, "bbo@example.com"), "warning names the typo")
	w.want(r.has(r.warns, "recorded no user ID"), "warning explains no user ID was recorded")
	reason, ok := w.ungrantedReason("bbo@example.com")
	w.want(ok && !strings.Contains(reason, "no longer a member of the organization"), "typo not recorded as departed")
}

func TestAccCloudAccessResource_EmailLookupForbiddenSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	caDepNotProvenApply(t, caDepInterceptEmailLookupFor("bob", http.StatusForbidden))
}

// A malformed organization collaborator lookup (missing or null results) is an
// error, not "nobody found": with a recorded ID and by-ID 404, revokes must
// still be skipped and the person must not be reported as departed.
func TestAccCloudAccessResource_MalformedOrgLookupFailsClosed(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "empty object", body: "{}"},
		{name: "null results", body: `{"results": null}`},
		{name: "null row", body: `{"results":[null]}`},
		{name: "blank row", body: `{"results":[{}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
			caDepLeave(w.m, caDepBob)
			w.rec.setIntercept(caDepInterceptEmailLookupRaw("bob", http.StatusOK, tc.body))
			w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
			r := w.apply("apply with malformed org lookup")
			w.want(!r.revoked(), "no revoke")
			w.want(w.m.hasMember(caDepCarol), "carol keeps access")
			reason, ok := w.ungrantedReason(caDepBob)
			w.want(ok && !strings.Contains(reason, "no longer a member of the organization"), "bob not recorded as departed")
			w.want(r.has(r.warns, "skipped every revoke"), "warning says revokes were skipped")
		})
	}
}

// bob is the only declared owner left; carol, an undeclared owner, must not be
// revoked because that could leave the cloud without an owner.
func TestAccCloudAccessResource_OnlyOwnerDepartedSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	initial := caDepOwner(caDepOwner(cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol), caDepBob), caDepCarol)
	w := caDepSetupDeparted(t, initial)
	caDepLeave(w.m, caDepBob)
	w.config(caDepOwner(cloudAccessConvertedHCL(false, caDepAlice, caDepBob), caDepBob))
	r := w.apply("apply: only declared owner departed")
	w.want(!r.revoked(), "no revoke")
	w.want(w.m.hasMember(caDepCarol), "carol, the only live owner, keeps access")
	w.want(r.has(r.warns, "could leave the cloud without an owner"), "warning explains the owner guard")
	w.want(r.has(r.warns, "no declared owner could be granted because each one left the organization"), "warning names the owner-guard cause")
	w.want(r.has(r.warns, "First declare another owner who is a member of the organization, then delete the departed entries"), "warning gives owner-guard advice")
	if r.has(r.warns, "so the next plan shows no changes") {
		t.Error("owner-guard warning must not tell the reader to delete the entries for a clean plan")
	}
	unmanaged := w.unmanaged()
	w.want(len(unmanaged) == 1 && strings.Contains(fmt.Sprint(unmanaged[0]["reason"]), "without an owner"), "unmanaged grant explains the skip")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && strings.Contains(reason, "no longer a member of the organization"), "bob recorded as departed")
}

// The owner guard is not too broad: another declared owner was granted, so an
// undeclared owner is still revoked.
func TestAccCloudAccessResource_OnlyOwnerDepartedOtherOwnerGrantedRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := newCADepWorkspace(t, "")
	caDepAddOrgMember(w.m, caDepDave, "ide_mock_dave", "usr_mock_dave")
	w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{
		caDepAlice: {BaseRole: "writer"},
		caDepBob:   {BaseRole: "owner"},
		caDepCarol: {BaseRole: "writer"},
		caDepDave:  {BaseRole: "owner"},
	}))
	w.refreshExisting()
	caDepLeave(w.m, caDepBob)
	w.config(caDepResourceHCL(false, map[string]caDepMemberDecl{
		caDepAlice: {BaseRole: "writer"},
		caDepBob:   {BaseRole: "owner"},
		caDepCarol: {BaseRole: "owner"},
	}))
	r := w.apply("apply: bob departed, carol owner granted, dave undeclared")
	w.want(r.revoked(), "dave revoked")
	w.want(!w.m.hasMember(caDepDave), "dave is gone")
	w.want(w.m.hasMember(caDepCarol), "carol remains")
	w.want(r.has(r.warns, "ran its revokes as configured"), "warning says revokes ran")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && strings.Contains(reason, "no longer a member of the organization"), "bob recorded as departed")
	w.want(len(w.unmanaged()) == 0, "no unmanaged grants")
}

// When the owner guard suppresses revokes, a dropped project role is recorded
// with the same owner-guard reason as the cloud-scope skip, not the
// grant-failure text.
func TestAccCloudAccessResource_OnlyOwnerDepartedDroppedProjectRoleUsesSameSkipReason(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := newCADepWorkspace(t, "")
	w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{
		caDepAlice: {BaseRole: "writer", Projects: map[string]string{"prj_converted_mock": "readonly"}},
		caDepBob:   {BaseRole: "owner"},
		caDepCarol: {BaseRole: "owner"},
	}))
	w.refreshExisting()
	caDepLeave(w.m, caDepBob)
	w.config(caDepResourceHCL(false, map[string]caDepMemberDecl{
		caDepAlice: {BaseRole: "writer"},
		caDepBob:   {BaseRole: "owner"},
	}))
	r := w.apply("apply: owner departed and alice project role dropped")
	w.want(!r.revoked(), "no cloud revoke")
	w.want(!r.has(r.writes, "/api/v2/projects/"), "no project revoke")
	w.want(w.m.hasMember(caDepCarol), "carol remains")
	w.want(r.has(r.warns, "removing someone who is or may be an owner"), "warning wording")
	w.want(r.has(r.warns, "First declare another owner who is a member of the organization, then delete the departed entries"), "warning gives owner-guard advice")
	if r.has(r.warns, "so the next plan shows no changes") {
		t.Error("owner-guard warning must not tell the reader to delete the entries for a clean plan")
	}
	unmanaged := w.unmanaged()
	w.want(len(unmanaged) == 2, "one cloud and one project skip recorded")
	foundProject := false
	for _, u := range unmanaged {
		reason := fmt.Sprint(u["reason"])
		w.want(strings.Contains(reason, "skipped: every revoke was skipped because no declared owner could be granted (each one left the organization)"), "skip reason names the owner guard")
		w.want(!strings.Contains(reason, "a grant this apply attempted failed"), "skip reason does not blame a grant")
		if fmt.Sprint(u["project_id"]) == "prj_converted_mock" {
			foundProject = true
			w.want(fmt.Sprint(u["email"]) == caDepAlice, "project skip names alice")
		} else if fmt.Sprint(u["email"]) == caDepCarol {
			w.want(u["project_id"] == nil, "cloud skip has null project")
		}
	}
	w.want(foundProject, "dropped project role is recorded")
}

// Two declared owners both departed: the owner-guard wording says every
// declared owner left, and the advice is to declare another owner before
// deleting the entries.
func TestAccCloudAccessResource_TwoDepartedOwnersOwnerGuardWordingAndAdvice(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := newCADepWorkspace(t, "")
	caDepAddOrgMember(w.m, caDepDave, "ide_mock_dave", "usr_mock_dave")
	w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{
		caDepAlice: {BaseRole: "writer"},
		caDepBob:   {BaseRole: "owner"},
		caDepCarol: {BaseRole: "owner"},
		caDepDave:  {BaseRole: "owner"},
	}))
	w.refreshExisting()
	caDepLeave(w.m, caDepBob)
	caDepLeave(w.m, caDepCarol)
	w.config(caDepResourceHCL(false, map[string]caDepMemberDecl{
		caDepAlice: {BaseRole: "writer"},
		caDepBob:   {BaseRole: "owner"},
		caDepCarol: {BaseRole: "owner"},
	}))
	r := w.apply("apply: two declared owners departed, dave undeclared owner")
	w.want(!r.revoked(), "no revoke")
	w.want(w.m.hasMember(caDepDave), "dave, the undeclared owner, keeps access")
	w.want(r.has(r.warns, "no declared owner could be granted because each one left the organization"), "warning uses plural owner-guard wording")
	w.want(r.has(r.warns, "removing someone who is or may be an owner"), "warning names the owner risk")
	w.want(r.has(r.warns, "First declare another owner who is a member of the organization, then delete the departed entries"), "warning gives owner-guard advice")
	if r.has(r.warns, "so the next plan shows no changes") {
		t.Error("owner-guard warning must not tell the reader to delete the entries for a clean plan")
	}
	for _, email := range []string{caDepBob, caDepCarol} {
		reason, ok := w.ungrantedReason(email)
		w.want(ok && strings.Contains(reason, "no longer a member of the organization"), email+" recorded as departed")
	}
	unmanaged := w.unmanaged()
	w.want(len(unmanaged) == 1 && strings.Contains(fmt.Sprint(unmanaged[0]["reason"]), "every revoke was skipped because no declared owner could be granted (each one left the organization)"), "skip reason uses plural owner-guard wording")
}

// their cloud removal cascades them, and either attempt would suppress the
// revokes again.
func TestAccCloudAccessResource_DepartedWithProjectRolesRevokesAndSkipsProjects(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	caDepMemberD := func(addBob, addCarol, addDave bool) map[string]caDepMemberDecl {
		m := map[string]caDepMemberDecl{
			caDepAlice: {BaseRole: "writer"},
		}
		if addBob {
			m[caDepBob] = caDepMemberDecl{BaseRole: "writer", Projects: map[string]string{"prj_converted_mock": "readonly"}}
		}
		if addCarol {
			m[caDepCarol] = caDepMemberDecl{BaseRole: "writer"}
		}
		if addDave {
			m[caDepDave] = caDepMemberDecl{BaseRole: "writer"}
		}
		return m
	}
	w := newCADepWorkspace(t, "")
	caDepAddOrgMember(w.m, caDepDave, "ide_mock_dave", "usr_mock_dave")
	w.setup(caDepResourceHCL(false, caDepMemberD(true, true, true)))
	w.refreshExisting()

	caDepLeave(w.m, caDepBob)
	w.config(caDepResourceHCL(false, caDepMemberD(true, true, false)))
	// No refresh: prior state still holds bob's project role, which must be
	// treated as cascaded rather than planned for a revoke.
	r := w.do("apply -refresh=false: bob departed with project, dave undeclared", "apply", "-auto-approve", "-refresh=false")
	w.want(r.ok, "apply with bob departed and dave undeclared")
	w.want(r.revoked(), "dave revoked")
	w.want(!w.m.hasMember(caDepDave), "dave is gone")
	w.want(!r.has(r.writes, "/api/v2/projects/"), "no project writes for the departed person")
	w.want(len(w.unmanaged()) == 0, "departed project roles are treated as cascaded")
	entries := w.ungranted()
	foundBob := false
	for _, e := range entries {
		if fmt.Sprint(e["email"]) == caDepBob {
			foundBob = true
			w.want(e["project_id"] == nil, "bob has only a cloud-level ungranted entry")
			w.want(strings.Contains(fmt.Sprint(e["reason"]), "no longer a member of the organization"), "bob recorded as departed")
		}
	}
	w.want(foundBob, "bob is recorded in ungranted_members")
}

func TestAccCloudAccessResource_TwoDepartedMembersRevokeAndCleanUp(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := newCADepWorkspace(t, "")
	caDepAddOrgMember(w.m, caDepDave, "ide_mock_dave", "usr_mock_dave")
	w.setup(cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol, caDepDave))
	w.refreshExisting()

	caDepLeave(w.m, caDepBob)
	caDepLeave(w.m, caDepCarol)
	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	r := w.apply("apply: bob and carol departed, dave undeclared")
	w.want(r.revoked(), "dave revoked")
	w.want(!w.m.hasMember(caDepDave), "dave is gone")
	for _, email := range []string{caDepBob, caDepCarol} {
		reason, ok := w.ungrantedReason(email)
		w.want(ok && strings.Contains(reason, "no longer a member of the organization"), email+" recorded as departed")
	}
	w.want(len(w.unmanaged()) == 0, "no unmanaged grants")

	r = w.do("plan after apply", "plan")
	w.want(r.ok && r.has(r.actions, "anyscale_cloud_access.test:update"), "still plans an update until entries are deleted")
	w.config(cloudAccessConvertedHCL(false, caDepAlice))
	r = w.apply("entries deleted")
	w.want(len(r.writes) == 0, "deleting departed entries writes nothing")
	r = w.do("plan clean", "plan")
	w.want(r.ok && len(r.actions) == 0, "clean plan")
}

func TestAccCloudAccessResource_OneDepartedOneGrantFailureSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	caDepLeave(w.m, caDepBob)
	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob, "ghost@example.com"))
	r := w.apply("apply: bob departed plus one real grant failure")
	w.want(!r.revoked(), "no revoke")
	w.want(w.m.hasMember(caDepCarol), "carol keeps access")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && strings.Contains(reason, "no longer a member of the organization"), "bob recorded as departed")
	reason, ok = w.ungrantedReason("ghost@example.com")
	w.want(ok && !strings.Contains(reason, "no longer a member of the organization"), "ghost is a real failure")
	w.want(r.has(r.warns, "skipped every revoke"), "warning says revokes were skipped")
	w.want(r.has(r.warns, "ghost@example.com"), "warning names the member whose grant failed")
	w.want(r.has(r.warns, "may still hold an earlier role"), "warning does not claim they lack the role")
	if r.has(r.warns, "and they do not have it") {
		t.Error("a failed lookup must not claim the member lacks the role")
	}
}

// Someone Terraform recorded as a member, removed, and invited again has a
// pending invitation; their old account is proven gone, so the departure is
// proven and revokes run without reading the invitation.
func TestAccCloudAccessResource_ReinvitedRecordedMemberStillRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	caDepLeave(w.m, caDepBob)
	w.rec.setIntercept(caDepPendingInvitationFor("bob"))
	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	r := w.apply("apply: recorded bob removed and invited again")
	w.want(r.revoked(), "carol revoked")
	w.want(!w.m.hasMember(caDepCarol), "carol is gone")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && strings.Contains(reason, "no longer a member of the organization"), "bob recorded in ungranted_members as departed")
	w.want(r.has(r.warns, "ran its revokes as configured"), "warning says revokes ran")
	if r.has(r.reqs, "/api/v2/organization_invitations") {
		t.Error("the cloud access reconcile must not read invitations")
	}
}

// A person who rejoins gets a new user ID. The recorded ID must become the new
// one; a later email change that still points at that ID must not be read as a
// departure using the stale ID.
func TestAccCloudAccessResource_RejoinedWithNewIDRecordsNewIDAndSkipsStaleProof(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))

	caDepLeave(w.m, caDepBob)
	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	r := w.apply("bob departed")
	w.want(r.revoked(), "carol revoked")

	caDepAddOrgMember(w.m, caDepBob, "ide_mock_bob2", "usr_mock_bob2")
	r = w.apply("bob rejoined with a new user ID")
	w.want(r.ok, "rejoin apply")
	w.want(w.m.memberUserID(caDepBob) == "usr_mock_bob2", "bob granted with the new user ID")

	// Bob's email changes and an undeclared member joins the cloud.
	w.m.inner.mu.Lock()
	delete(w.m.inner.orgMembers, caDepBob)
	w.m.inner.orgMembers["bob.new@example.com"] = struct{ identityID, userID string }{identityID: "ide_mock_bob2", userID: "usr_mock_bob2"}
	if mem, ok := w.m.inner.members[caDepBob]; ok {
		mem["email"] = "bob.new@example.com"
		w.m.inner.members["bob.new@example.com"] = mem
		delete(w.m.inner.members, caDepBob)
	}
	w.m.inner.members[caDepDave] = map[string]any{
		"email": caDepDave, "user_id": "usr_mock_dave", "permission_level": "writer", "deny_roles": []string{},
	}
	w.m.inner.orgMembers[caDepDave] = struct{ identityID, userID string }{identityID: "ide_mock_dave", userID: "usr_mock_dave"}
	w.m.inner.mu.Unlock()

	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	r = w.apply("apply: old email absent while the recorded ID is still on the cloud")
	w.want(!r.revoked(), "no revoke: recorded new ID is still in the cloud member list")
	w.want(w.m.hasMember(caDepDave), "dave keeps access")
	w.want(w.m.hasMember("bob.new@example.com"), "bob's renamed member stays")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && !strings.Contains(reason, "no longer a member of the organization"), "old email not recorded as departed")
	w.want(r.has(r.warns, caDepBob), "warning names bob")
	w.want(r.has(r.warns, "still in the cloud's member list"), "warning names the cloud member list")
	w.want(r.has(r.warns, "If their email changed"), "still-member warning suggests checking the email")
}

// Removing a person from member drops their recorded user ID, because an
// apply keeps only declared emails. If they later leave the organization and
// are declared again, Terraform has no recorded ID for them, so revokes stay
// skipped.
func TestAccCloudAccessResource_RemovedMemberIDPrunedThenReaddedSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	ids := caDepRecordedUserIDs(t, w.workDir)
	w.want(ids[caDepBob] == "usr_mock_bob", "bob's user ID recorded at setup")

	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepCarol))
	w.apply("remove bob from member")
	ids = caDepRecordedUserIDs(t, w.workDir)
	_, hasBob := ids[caDepBob]
	w.want(!hasBob, "removing bob from member drops his recorded user ID")
	w.want(ids[caDepAlice] != "" && ids[caDepCarol] != "", "declared members keep their recorded user IDs")

	// Bob leaves the organization and an undeclared member is on the cloud.
	// Declaring bob again cannot prove his departure without a recorded ID.
	caDepLeave(w.m, caDepBob)
	w.m.inner.mu.Lock()
	w.m.inner.members[caDepDave] = map[string]any{
		"email":            caDepDave,
		"user_id":          "usr_mock_dave",
		"permission_level": "writer",
		"deny_roles":       []string{},
	}
	w.m.inner.orgMembers[caDepDave] = struct{ identityID, userID string }{identityID: "ide_mock_dave", userID: "usr_mock_dave"}
	w.m.inner.mu.Unlock()
	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	r := w.apply("apply: bob declared again with no recorded user ID")
	w.want(!r.revoked(), "no revoke")
	w.want(w.m.hasMember(caDepDave), "dave keeps access")
	w.want(r.has(r.warns, caDepBob), "warning names bob")
	w.want(r.has(r.warns, "recorded no user ID"), "warning explains no user ID was recorded")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && !strings.Contains(reason, "no longer a member of the organization"), "bob not recorded as departed")
}

// The owner guard counts a member whose roles could not be read (empty
// base_roles) as possibly an owner. Only declared owner bob departed; carol,
// the one undeclared cloud member, reports no base role, so no revoke runs.
func TestAccCloudAccessResource_OnlyOwnerDepartedMemberWithNoBaseRoleSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	initial := caDepOwner(cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol), caDepBob)
	w := caDepSetupDeparted(t, initial)
	caDepLeave(w.m, caDepBob)
	w.rec.setIntercept(caDepInterceptRolesWithdrawingBaseRoles(w.m, map[string]bool{caDepCarol: true}))
	w.config(caDepOwner(cloudAccessConvertedHCL(false, caDepAlice, caDepBob), caDepBob))
	r := w.apply("apply: only declared owner departed, undeclared member has no base role")
	w.want(!r.revoked(), "no revoke")
	w.want(w.m.hasMember(caDepCarol), "carol keeps access")
	w.want(r.has(r.warns, "could leave the cloud without an owner"), "warning explains the owner guard")
	w.want(r.has(r.warns, "First declare another owner who is a member of the organization, then delete the departed entries"), "warning gives owner-guard advice")
	unmanaged := w.unmanaged()
	w.want(len(unmanaged) == 1 && strings.Contains(fmt.Sprint(unmanaged[0]["reason"]), "every revoke was skipped because no declared owner could be granted"), "unmanaged grants records the owner-guard skip")
}

// On upgrade, Read records user IDs during an apply with no configuration
// change. Once bob leaves, that recorded ID proves the departure and the
// undeclared carol is revoked.
func TestAccCloudAccessResource_NoChangeApplyRecordsIDsForLaterDeparture(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	outer := caDepPrivateOuter(t, w.workDir)
	delete(outer, "member_user_ids")
	caDepWritePrivateOuter(t, w.workDir, outer)
	w.want(len(caDepRecordedUserIDs(t, w.workDir)) == 0, "no recorded IDs before the no-change apply")

	r := w.apply("apply with no configuration change")
	w.want(len(r.writes) == 0, "no-change apply writes nothing")
	ids := caDepRecordedUserIDs(t, w.workDir)
	w.want(ids[caDepAlice] != "" && ids[caDepBob] != "" && ids[caDepCarol] != "", "Read recorded every visible member's user ID")

	caDepLeave(w.m, caDepBob)
	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	r = w.apply("apply: bob departed and carol dropped")
	w.want(r.revoked(), "carol revoked")
	w.want(!w.m.hasMember(caDepCarol), "carol is gone")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && strings.Contains(reason, "no longer a member of the organization"), "bob recorded as departed")
}

// A declared email whose lookup failed keeps its recorded ID across applies.
// After a departed apply, a new undeclared member on the cloud is still
// revoked, and the departed member is still proven departed.
func TestAccCloudAccessResource_DepartedMemberKeepsRecordedIDAcrossApplies(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	caDepLeave(w.m, caDepBob)
	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	r := w.apply("first apply: bob departed, carol dropped")
	w.want(r.revoked(), "carol revoked")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && strings.Contains(reason, "no longer a member of the organization"), "bob recorded as departed")
	ids := caDepRecordedUserIDs(t, w.workDir)
	w.want(ids[caDepBob] == "usr_mock_bob", "bob's recorded ID kept after the departed apply")

	w.m.inner.mu.Lock()
	w.m.inner.members[caDepDave] = map[string]any{
		"email":            caDepDave,
		"user_id":          "usr_mock_dave",
		"permission_level": "writer",
		"deny_roles":       []string{},
	}
	w.m.inner.orgMembers[caDepDave] = struct{ identityID, userID string }{identityID: "ide_mock_dave", userID: "usr_mock_dave"}
	w.m.inner.mu.Unlock()
	r = w.apply("second apply: new undeclared member joins")
	w.want(r.revoked(), "dave revoked")
	w.want(!w.m.hasMember(caDepDave), "dave is gone")
	reason, ok = w.ungrantedReason(caDepBob)
	w.want(ok && strings.Contains(reason, "no longer a member of the organization"), "bob still recorded as departed")
	if r.has(r.warns, "recorded no user ID") {
		t.Error("a kept recorded ID must not be reported as missing")
	}
}

// A 404 from the email list route is an error, not "nobody found": with a
// recorded ID and a by-ID 404, revokes must stay skipped.
func TestAccCloudAccessResource_EmailLookupNotFoundSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w, r := caDepNotProvenApply(t, caDepInterceptEmailLookupFor("bob", http.StatusNotFound))
	w.want(r.has(r.warns, "skipped every revoke"), "warning says revokes were skipped")
}

func TestAccCloudAccessResource_PendingInviteeSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob, "pending@example.com"))
	r := w.apply("apply: pending invitee declared, carol undeclared")
	w.want(!r.revoked(), "no revoke")
	w.want(w.m.hasMember(caDepCarol), "carol keeps access")
	w.want(r.has(r.warns, "pending@example.com"), "warning names the pending invitee")
	w.want(r.has(r.warns, "pending invitation"), "warning mentions pending invitations")
	w.want(r.has(r.warns, "recorded no user ID"), "warning says no user ID was recorded")
	w.want(r.has(r.warns, "revokes stay skipped until they accept"), "warning says revokes stay skipped until acceptance")
}

// A private-state value that cannot be parsed counts as no record: the
// departure cannot be proven, so revokes are skipped.
func TestAccCloudAccessResource_UnparseablePrivateStateSkipsRevokes(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	caDepLeave(w.m, caDepBob)
	caDepSetRawUserIDs(t, w.workDir, "[]")

	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	r := w.apply("apply with unparseable recorded IDs")
	w.want(!r.revoked(), "no revoke")
	w.want(w.m.hasMember(caDepCarol), "carol keeps access")
	w.want(r.has(r.warns, caDepBob), "warning names bob")
	w.want(r.has(r.warns, "recorded no user ID"), "warning explains no user ID was recorded")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && !strings.Contains(reason, "no longer a member of the organization"), "bob not recorded as departed")
}

// A member who left before this provider recorded user IDs stays stuck until
// their entry is deleted; the warning must name them and say so.
func TestAccCloudAccessResource_WithoutRecordedUserIDSkipsRevokesAndNamesMember(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caDepSetupDeparted(t, cloudAccessConvertedHCL(false, caDepAlice, caDepBob, caDepCarol))
	caDepLeave(w.m, caDepBob)
	outer := caDepPrivateOuter(t, w.workDir)
	delete(outer, "member_user_ids")
	caDepWritePrivateOuter(t, w.workDir, outer)

	w.config(cloudAccessConvertedHCL(false, caDepAlice, caDepBob))
	r := w.apply("apply: bob has no recorded user ID")
	w.want(!r.revoked(), "no revoke")
	w.want(w.m.hasMember(caDepCarol), "carol keeps access")
	w.want(r.has(r.warns, caDepBob), "warning names bob")
	w.want(r.has(r.warns, "recorded no user ID"), "warning explains no user ID was recorded")
	w.want(r.has(r.warns, "delete their entry in member"), "warning says deleting the entry lets revokes run")
	reason, ok := w.ungrantedReason(caDepBob)
	w.want(ok && !strings.Contains(reason, "no longer a member of the organization"), "bob not recorded as departed")
}
