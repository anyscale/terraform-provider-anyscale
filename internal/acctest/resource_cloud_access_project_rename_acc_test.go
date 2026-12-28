package acctest

import (
	"fmt"
	"maps"
	"sort"
	"strings"
	"testing"
)

// These tests drive the real Terraform CLI against a stateful mock. They cover a
// member whose email address changes while their user ID and project roles stay:
// the project roles state holds for them must follow them, so that a role still
// declared is kept and a dropped one is revoked.
//
// Reading the backend says an identity provider's update changes the email this
// way; no live run has confirmed it.

const (
	caRenOld       = "dave@example.com"
	caRenNew       = "dave.new@example.com"
	caRenUserID    = "usr_mock_dave"
	caRenErin      = "erin@example.com"
	caRenErinNew   = "erin.new@example.com"
	caRenKept      = "prj_kept_mock"
	caRenDropped   = "prj_dropped_mock"
	caRenPlanFile  = "saved.tfplan"
	caRenNoChanges = "the next plan has no changes"
)

func caRenBoth() map[string]string {
	return map[string]string{caRenKept: "readonly", caRenDropped: "readonly"}
}

func caRenKeptOnly() map[string]string { return map[string]string{caRenKept: "readonly"} }

// caRenRename changes a person's email everywhere the API reports it.
func caRenRename(m *cloudAccessConvertedMock, from, to string) {
	m.inner.mu.Lock()
	defer m.inner.mu.Unlock()
	m.inner.orgMembers[to] = m.inner.orgMembers[from]
	delete(m.inner.orgMembers, from)
	row := m.inner.members[from]
	row["email"] = to
	m.inner.members[to] = row
	delete(m.inner.members, from)
	for _, rows := range m.inner.projectCollaborators {
		if c, ok := rows[from]; ok {
			rows[to] = c
			delete(rows, from)
		}
	}
}

// caRenLive formats the live project roles as "project:email=level".
func caRenLive(m *cloudAccessConvertedMock) string {
	m.inner.mu.Lock()
	defer m.inner.mu.Unlock()
	roles := map[string]map[string]string{}
	for project, rows := range m.inner.projectCollaborators {
		for email, c := range rows {
			if roles[email] == nil {
				roles[email] = map[string]string{}
			}
			roles[email][project] = c.permissionLevel
		}
	}
	return caRenFormat(roles)
}

// caRenFormat formats email to project roles the way caRenLive does.
func caRenFormat(roles map[string]map[string]string) string {
	var out []string
	for email, projects := range roles {
		for project, level := range projects {
			out = append(out, fmt.Sprintf("%s:%s=%s", project, email, level))
		}
	}
	sort.Strings(out)
	return "{" + strings.Join(out, " ") + "}"
}

// caRenConfig declares bob as the owner and everyone in members as a writer with
// the given project roles.
func caRenConfig(members map[string]map[string]string) string {
	decl := map[string]caDepMemberDecl{caDepBob: {BaseRole: "owner"}}
	for email, projects := range members {
		decl[email] = caDepMemberDecl{BaseRole: "writer", Projects: maps.Clone(projects)}
	}
	return caDepResourceHCL(false, decl)
}

// caRenWorkspace applies members and leaves their user IDs recorded.
func caRenWorkspace(t *testing.T, members map[string]map[string]string) *caDepWorkspace {
	t.Helper()
	w := newCADepWorkspace(t, "")
	for email, userID := range map[string]string{caDepBob: "usr_mock_bob", caRenOld: caRenUserID, caRenErin: "usr_mock_erin"} {
		caDepAddOrgMember(w.m, email, "ide_mock_"+userID, userID)
	}
	w.setup(caRenConfig(members))
	w.refreshExisting()
	if got, want := caRenLive(w.m), caRenFormat(members); got != want {
		t.Fatalf("precondition: live project roles %s, want %s", got, want)
	}
	return w
}

// caRenApplySaved exists because caDepWorkspace.do appends flags, and Terraform
// takes none after a plan file.
func caRenApplySaved(w *caDepWorkspace) {
	w.t.Helper()
	w.rec.take()
	_, out, err := w.run("apply", "-json", "-no-color", caRenPlanFile)
	_, writes := w.rec.take()
	w.t.Logf("[apply the saved plan] writes=%v", writes)
	if err != nil {
		w.t.Fatalf("applying the saved plan: %v\n%s", err, out)
	}
}

// caRenWant checks the live project roles after a step.
func caRenWant(w *caDepWorkspace, step string, want map[string]map[string]string) {
	w.t.Helper()
	got := caRenLive(w.m)
	w.want(got == caRenFormat(want), fmt.Sprintf("%s: live project roles %s, got %s", step, caRenFormat(want), got))
}

// caRenWantSettled checks the live project roles, that nothing is reported, and
// that the next plan is empty.
func caRenWantSettled(w *caDepWorkspace, step string, want map[string]map[string]string) {
	w.t.Helper()
	caRenWant(w, step, want)
	unmanaged, ungranted := w.unmanaged(), w.ungranted()
	w.want(len(unmanaged) == 0, fmt.Sprintf("%s: nothing in unmanaged_grants, got %v", step, unmanaged))
	w.want(len(ungranted) == 0, fmt.Sprintf("%s: nothing in ungranted_members, got %v", step, ungranted))
	next := w.do(step+": next plan", "plan")
	w.want(next.ok && len(next.actions) == 0, step+": "+caRenNoChanges)
}

// The email changes after a plan is saved, or before an ordinary plan and apply.
// Both reads that carry project roles forward are covered: the refresh on the
// ordinary path, the reconcile on the saved one.
func TestAccCloudAccessResource_ProjectRolesFollowRename(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	for _, path := range []string{"saved_plan", "ordinary"} {
		for _, tc := range []struct {
			name          string
			rename        bool
			before, after map[string]string
		}{
			{"kept", true, caRenKeptOnly(), caRenKeptOnly()},
			{"dropped", true, caRenBoth(), caRenKeptOnly()},
			{"all_dropped", true, caRenKeptOnly(), nil},
			{"control_dropped_no_rename", false, caRenBoth(), caRenKeptOnly()},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				w := caRenWorkspace(t, map[string]map[string]string{caRenOld: tc.before})
				email := caRenOld
				if tc.rename {
					email = caRenNew
				}
				w.config(caRenConfig(map[string]map[string]string{email: tc.after}))
				if path == "saved_plan" {
					w.want(w.do("save the plan", "plan", "-out="+caRenPlanFile).ok, "the plan succeeds")
				}
				if tc.rename {
					caRenRename(w.m, caRenOld, caRenNew)
				}
				if path == "saved_plan" {
					caRenApplySaved(w)
				} else {
					w.apply("refresh, plan and apply")
				}
				w.want(w.m.memberUserID(email) == caRenUserID, "the person keeps their cloud membership")
				caRenWantSettled(w, "after the apply", map[string]map[string]string{email: tc.after})
			})
		}
	}
}

func TestAccCloudAccessResource_ProjectRolesFollowRenameCases(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	type roles = map[string]map[string]string

	// The address in the member list is the only sign of who they are now. Their
	// cloud removal takes the project roles with it, so nothing is left to report.
	t.Run("undeclared_saved_plan", func(t *testing.T) {
		t.Parallel()
		w := caRenWorkspace(t, roles{caRenOld: caRenBoth()})
		w.config(caRenConfig(nil))
		w.want(w.do("save the plan", "plan", "-out="+caRenPlanFile).ok, "the plan succeeds")
		caRenRename(w.m, caRenOld, caRenNew)
		caRenApplySaved(w)
		w.want(!w.m.hasMember(caRenNew), "the undeclared person is off the cloud")
		caRenWantSettled(w, "after the apply", nil)
	})

	// The old address now belongs to someone else, who must not inherit the entry.
	t.Run("old_address_reused", func(t *testing.T) {
		t.Parallel()
		w := caRenWorkspace(t, roles{caRenOld: caRenBoth()})
		caRenRename(w.m, caRenOld, caRenNew)
		caDepAddOrgMember(w.m, caRenOld, "ide_mock_usr_mock_other", "usr_mock_other")
		w.m.inner.mu.Lock()
		other := maps.Clone(w.m.inner.members[caRenNew])
		other["email"], other["user_id"] = caRenOld, "usr_mock_other"
		w.m.inner.members[caRenOld] = other
		w.m.inner.mu.Unlock()
		w.config(caRenConfig(roles{caRenNew: caRenKeptOnly(), caRenOld: nil}))
		w.apply("the original person's role is dropped")
		w.want(w.m.memberUserID(caRenOld) == "usr_mock_other", "the new holder stays on the cloud")
		caRenWantSettled(w, "after the apply", roles{caRenNew: caRenKeptOnly()})
	})

	// While both addresses are declared a grant fails, so nothing is revoked. The
	// joined entry then lets the next apply find the dropped role.
	t.Run("both_declared_then_old_deleted", func(t *testing.T) {
		t.Parallel()
		dropped := map[string]string{caRenDropped: "readonly"}
		w := caRenWorkspace(t, roles{caRenOld: dropped})
		caRenRename(w.m, caRenOld, caRenNew)
		w.config(caRenConfig(roles{caRenOld: dropped, caRenNew: caRenKeptOnly()}))
		r := w.apply("both addresses declared")
		w.want(!r.revoked(), "nothing is revoked while both are declared")
		_, listed := w.ungrantedReason(caRenOld)
		w.want(listed, "the old address is in ungranted_members")
		caRenWant(w, "both declared", roles{caRenNew: caRenBoth()})
		w.config(caRenConfig(roles{caRenNew: caRenKeptOnly()}))
		w.apply("the old entry is deleted")
		caRenWantSettled(w, "old entry deleted", roles{caRenNew: caRenKeptOnly()})
	})

	t.Run("old_address_kept_then_replaced", func(t *testing.T) {
		t.Parallel()
		w := caRenWorkspace(t, roles{caRenOld: caRenBoth()})
		caRenRename(w.m, caRenOld, caRenNew)
		for _, step := range []string{"old address kept", "old address kept again"} {
			r := w.apply(step)
			w.want(!r.revoked(), step+": every revoke is skipped")
			_, listed := w.ungrantedReason(caRenOld)
			w.want(listed, step+": the old address is in ungranted_members")
			caRenWant(w, step, roles{caRenNew: caRenBoth()})
		}
		w.config(caRenConfig(roles{caRenNew: caRenKeptOnly()}))
		w.apply("the address is replaced and a role dropped")
		caRenWantSettled(w, "address replaced", roles{caRenNew: caRenKeptOnly()})
	})

	t.Run("level_changed", func(t *testing.T) {
		t.Parallel()
		w := caRenWorkspace(t, roles{caRenOld: caRenKeptOnly()})
		caRenRename(w.m, caRenOld, caRenNew)
		want := roles{caRenNew: {caRenKept: "write"}}
		w.config(caRenConfig(want))
		w.apply("the level changes with the address")
		caRenWantSettled(w, "after the apply", want)
	})

	t.Run("two_people_renamed", func(t *testing.T) {
		t.Parallel()
		w := caRenWorkspace(t, roles{caRenOld: caRenBoth(), caRenErin: caRenBoth()})
		caRenRename(w.m, caRenOld, caRenNew)
		caRenRename(w.m, caRenErin, caRenErinNew)
		want := roles{caRenNew: caRenKeptOnly(), caRenErinNew: {caRenDropped: "readonly"}}
		w.config(caRenConfig(want))
		w.apply("each drops a different role")
		caRenWantSettled(w, "after the apply", want)
	})

	// The limit: without a recorded ID nothing links the two addresses, so the
	// dropped role stays and is not reported.
	t.Run("no_recorded_id", func(t *testing.T) {
		t.Parallel()
		w := caRenWorkspace(t, roles{caRenOld: caRenBoth()})
		caDepSetRawUserIDs(t, w.workDir, "{}")
		caRenRename(w.m, caRenOld, caRenNew)
		w.config(caRenConfig(roles{caRenNew: caRenKeptOnly()}))
		w.apply("no user ID is recorded")
		caRenWantSettled(w, "after the apply", roles{caRenNew: caRenBoth()})
	})
}
