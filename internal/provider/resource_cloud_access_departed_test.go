package provider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
)

type caFakePrivate struct {
	data   map[string][]byte
	getErr diag.Diagnostics
	setErr diag.Diagnostics
	sets   int
}

func (f *caFakePrivate) GetKey(_ context.Context, key string) ([]byte, diag.Diagnostics) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return f.data[key], nil
}

func (f *caFakePrivate) SetKey(_ context.Context, key string, value []byte) diag.Diagnostics {
	f.sets++
	if f.setErr != nil {
		return f.setErr
	}
	if f.data == nil {
		f.data = map[string][]byte{}
	}
	f.data[key] = append([]byte(nil), value...)
	return nil
}

func TestCloudAccessKnownUserIDs_RoundTripAndUnparseable(t *testing.T) {
	ctx := context.Background()

	t.Run("nil private state is no record and does not panic", func(t *testing.T) {
		if got := readCloudAccessKnownUserIDs(ctx, (*caFakePrivate)(nil)); len(got) != 0 {
			t.Errorf("want empty map, got %v", got)
		}
		if diags := writeCloudAccessKnownUserIDs(ctx, (*caFakePrivate)(nil), map[string]string{"a": "u"}); diags.HasError() {
			t.Errorf("writing to nil private state must be a no-op, got %v", diags)
		}
	})

	t.Run("write folds keys and drops empty IDs; read restores them", func(t *testing.T) {
		p := &caFakePrivate{}
		diags := writeCloudAccessKnownUserIDs(ctx, p, map[string]string{
			"Alice@Example.com": " usr_a ",
			"bob@example.com":   "",
		})
		if diags.HasError() {
			t.Fatalf("unexpected error: %v", diags)
		}
		got := readCloudAccessKnownUserIDs(ctx, p)
		if len(got) != 1 || got["alice@example.com"] != " usr_a " {
			t.Errorf("round trip = %v, want alice@example.com -> ' usr_a '", got)
		}
	})

	for name, raw := range map[string]string{
		"empty bytes":      "",
		"unparseable JSON": "[]",
		"JSON null":        "null",
		"wrong value type": `{"alice@example.com": 7}`,
	} {
		t.Run("unparseable counts as no record: "+name, func(t *testing.T) {
			p := &caFakePrivate{data: map[string][]byte{cloudAccessMemberUserIDsKey: []byte(raw)}}
			if got := readCloudAccessKnownUserIDs(ctx, p); len(got) != 0 {
				t.Errorf("want empty map for %q, got %v", raw, got)
			}
		})
	}

	t.Run("GetKey diagnostic counts as no record", func(t *testing.T) {
		p := &caFakePrivate{
			data:   map[string][]byte{cloudAccessMemberUserIDsKey: []byte(`{"alice@example.com":"usr_a"}`)},
			getErr: diag.Diagnostics{diag.NewErrorDiagnostic("boom", "read failed")},
		}
		if got := readCloudAccessKnownUserIDs(ctx, p); len(got) != 0 {
			t.Errorf("want empty map when GetKey errors, got %v", got)
		}
	})
}

func TestReconcileCloudAccess_DepartedMemberIsRecordedAndRevokesRun(t *testing.T) {
	const cloudID = "cld_departed_unit"
	mock := &cloudAccessReconcileMock{
		callerUserID: "usr_caller", callerEmail: "operator@example.com",
		members: map[string]cloudAccessMockMember{
			"undeclared@example.com": {IdentityID: "idn_u", UserID: "usr_u", BaseRoles: []string{"writer"}},
		},
		orgMembers: map[string]cloudAccessMockIdentity{
			"alice@example.com": {IdentityID: "idn_a", UserID: "usr_a"},
		},
	}
	opts := cloudAccessApplyOptions()
	opts.Known = map[string]string{"bob@example.com": "usr_bob"}

	result, diags := reconcileCloudAccess(context.Background(),
		cloudAccessTestClient(t, mock.handler(t, cloudID)), cloudID,
		cloudAccessDesired(
			cloudAccessDesiredMember{Email: "alice@example.com", BaseRole: "writer"},
			cloudAccessDesiredMember{Email: "bob@example.com", BaseRole: "writer"},
		), opts)

	if diags.HasError() {
		t.Fatalf("unexpected error: %v", diags)
	}
	if mock.members["undeclared@example.com"].IdentityID != "" {
		t.Errorf("undeclared member was not revoked: %v", mock.memberEmails())
	}
	if len(result.Ungranted) != 1 || result.Ungranted[0].Email.ValueString() != "bob@example.com" {
		t.Fatalf("want bob recorded as ungranted, got %+v", result.Ungranted)
	}
	if !strings.Contains(result.Ungranted[0].Reason.ValueString(), "no longer a member of the organization") {
		t.Errorf("bob reason = %q", result.Ungranted[0].Reason.ValueString())
	}
	if result.Resolved["alice@example.com"] != "usr_a" {
		t.Errorf("resolved = %v, want alice@example.com -> usr_a", result.Resolved)
	}
	if len(result.Unmanaged) != 0 {
		t.Errorf("want no unmanaged grants, got %+v", result.Unmanaged)
	}
	w := cloudAccessFindWarning(diags, "Some Members Could Not Be Granted")
	if w == nil || !strings.Contains(w.Detail(), "bob@example.com") || !strings.Contains(w.Detail(), "ran its revokes") {
		t.Errorf("want a departed-only warning naming bob and saying revokes ran, got %v", diags)
	}
}

func TestReconcileCloudAccess_DepartedWithoutRecordedIDSkipsRevokes(t *testing.T) {
	const cloudID = "cld_departed_noid"
	mock := &cloudAccessReconcileMock{
		callerUserID: "usr_caller", callerEmail: "operator@example.com",
		members: map[string]cloudAccessMockMember{
			"undeclared@example.com": {IdentityID: "idn_u", UserID: "usr_u", BaseRoles: []string{"writer"}},
		},
		orgMembers: map[string]cloudAccessMockIdentity{
			"alice@example.com": {IdentityID: "idn_a", UserID: "usr_a"},
		},
	}

	result, diags := reconcileCloudAccess(context.Background(),
		cloudAccessTestClient(t, mock.handler(t, cloudID)), cloudID,
		cloudAccessDesired(
			cloudAccessDesiredMember{Email: "alice@example.com", BaseRole: "writer"},
			cloudAccessDesiredMember{Email: "bob@example.com", BaseRole: "writer"},
		), cloudAccessApplyOptions())

	if diags.HasError() {
		t.Fatalf("unexpected error: %v", diags)
	}
	if _, ok := mock.members["undeclared@example.com"]; !ok {
		t.Error("revoke ran with no recorded user ID")
	}
	if len(result.Unmanaged) != 1 || !strings.Contains(result.Unmanaged[0].Reason.ValueString(), "skipped") {
		t.Errorf("want undeclared recorded as skipped, got %+v", result.Unmanaged)
	}
	w := cloudAccessFindWarning(diags, "Some Members Could Not Be Granted")
	if w == nil || !strings.Contains(w.Detail(), "bob@example.com") || !strings.Contains(w.Detail(), "recorded no user ID") {
		t.Errorf("warning must name bob and say no user ID was recorded, got %v", diags)
	}
}

// A write payload must be a JSON object, never a bare value the reader would
// discard.
func TestCloudAccessKnownUserIDs_PayloadShape(t *testing.T) {
	p := &caFakePrivate{}
	if diags := writeCloudAccessKnownUserIDs(context.Background(), p, map[string]string{"a@example.com": "usr_a"}); diags.HasError() {
		t.Fatalf("unexpected error: %v", diags)
	}
	var parsed map[string]string
	if err := json.Unmarshal(p.data[cloudAccessMemberUserIDsKey], &parsed); err != nil {
		t.Fatalf("payload is not a JSON object: %v", err)
	}
	if parsed["a@example.com"] != "usr_a" {
		t.Errorf("payload = %v", parsed)
	}
}
