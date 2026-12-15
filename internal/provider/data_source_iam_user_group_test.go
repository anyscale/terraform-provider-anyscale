package provider

import (
	"reflect"
	"testing"
)

func TestUserGroupOrganizationRoleFromBindings(t *testing.T) {
	b := func(roleID string) roleBindingSummary { return roleBindingSummary{RoleID: roleID} }
	str := func(s string) *string { return &s }

	tests := []struct {
		name      string
		bindings  []roleBindingSummary
		wantOK    bool
		wantBase  *string
		wantExtra []string
	}{
		{
			name:     "no bindings",
			bindings: nil,
			wantOK:   false,
		},
		{
			name:     "unmapped roles only",
			bindings: []roleBindingSummary{b("rol_custom0000000000000000000a"), b("rol_cloudowner00000000000000000")},
			wantOK:   false,
		},
		{
			name:      "collaborator",
			bindings:  []roleBindingSummary{b(organizationRoleIDCollaborator)},
			wantOK:    true,
			wantBase:  str("collaborator"),
			wantExtra: nil,
		},
		{
			name:      "owner",
			bindings:  []roleBindingSummary{b(organizationRoleIDOwner)},
			wantOK:    true,
			wantBase:  str("owner"),
			wantExtra: nil,
		},
		{
			name:      "owner wins over collaborator",
			bindings:  []roleBindingSummary{b(organizationRoleIDCollaborator), b(organizationRoleIDOwner)},
			wantOK:    true,
			wantBase:  str("owner"),
			wantExtra: nil,
		},
		{
			name:      "image reader with base-image deny is no-base",
			bindings:  []roleBindingSummary{b(organizationRoleIDImageReader), b(organizationRoleIDBaseImageDeny)},
			wantOK:    true,
			wantBase:  nil,
			wantExtra: []string{"image_reader_no_base_images"},
		},
		{
			name:      "no-base is order independent",
			bindings:  []roleBindingSummary{b(organizationRoleIDBaseImageDeny), b(organizationRoleIDImageReader)},
			wantOK:    true,
			wantBase:  nil,
			wantExtra: []string{"image_reader_no_base_images"},
		},
		{
			name:      "image reader alone is plain image_reader",
			bindings:  []roleBindingSummary{b(organizationRoleIDImageReader)},
			wantOK:    true,
			wantBase:  nil,
			wantExtra: []string{"image_reader"},
		},
		{
			name:     "base-image deny alone is ignored",
			bindings: []roleBindingSummary{b(organizationRoleIDBaseImageDeny)},
			wantOK:   false,
		},
		{
			name:      "collaborator with base-image deny alone has no additional role",
			bindings:  []roleBindingSummary{b(organizationRoleIDCollaborator), b(organizationRoleIDBaseImageDeny)},
			wantOK:    true,
			wantBase:  str("collaborator"),
			wantExtra: nil,
		},
		{
			name: "owner, collaborator, image reader and an unmapped role",
			bindings: []roleBindingSummary{
				b(organizationRoleIDCollaborator),
				b(organizationRoleIDOwner),
				b("rol_custom0000000000000000000b"),
				b(organizationRoleIDImageReader),
			},
			wantOK:    true,
			wantBase:  str("owner"),
			wantExtra: []string{"image_reader"},
		},
		{
			name:      "repeated role is deduplicated",
			bindings:  []roleBindingSummary{b(organizationRoleIDImageReader), b(organizationRoleIDImageReader)},
			wantOK:    true,
			wantBase:  nil,
			wantExtra: []string{"image_reader"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := userGroupOrganizationRoleFromBindings(tc.bindings)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				if got != nil {
					t.Fatalf("perms = %+v, want nil", got)
				}
				return
			}
			if !reflect.DeepEqual(got.BaseRole, tc.wantBase) {
				t.Errorf("base_role = %v, want %v", ptrValue(got.BaseRole), ptrValue(tc.wantBase))
			}
			if !reflect.DeepEqual(got.AdditionalRoles, tc.wantExtra) {
				t.Errorf("additional_roles = %v, want %v", got.AdditionalRoles, tc.wantExtra)
			}
		})
	}
}

func ptrValue(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// TestOrganizationRoleIDsPinned pins the platform role IDs to the values the
// roles API returns. The mapping compares by ID, so a drifted constant would
// otherwise fail silently: the data source would fall back to the legacy
// value. The literals here make a wrong constant fail a test.
func TestOrganizationRoleIDsPinned(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{"owner", organizationRoleIDOwner, "rol_zdti5dxw7jy7bsekx179sfe13b"},
		{"collaborator", organizationRoleIDCollaborator, "rol_jvjurnh6uirmia57i65h915be5"},
		{"image_reader", organizationRoleIDImageReader, "rol_watexuwhbi81t7wyjdxmt5ry9a"},
		{"base_image_deny", organizationRoleIDBaseImageDeny, "rol_kdbnruk5t6ol7zyg3g71mvcpii"},
	}
	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("%s role ID = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}
