package app

import (
	"slices"
	"testing"
)

func TestAdminAuditInviteGrants(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	group := createPermissionGroupAsAdmin(t, admin, "private team", []string{PermissionUsersView})
	const base = "/api/admin/registration-invites"
	var invite RegistrationInvite
	if code := admin.do("POST", base, map[string]int{"maxUses": 1}, &invite); code != 201 || invite.Code == "" {
		t.Fatalf("create invite=%d", code)
	}
	path := base + "/" + invite.ID
	edit := map[string]any{
		"expectedMaxUses": 1, "expectedUsedCount": 0, "currentPassword": admin.password,
		"expectedPermissionGroupIds": []string{}, "permissionGroupIds": []string{group},
	}
	auditRequest(t, admin, "POST", path+"/groups", edit, 200)
	auditRequest(t, admin, "POST", path+"/groups", edit, 409)
	edit["expectedPermissionGroupIds"] = []string{group}
	auditRequest(t, admin, "POST", path+"/groups", edit, 200)
	auditRequest(t, admin, "POST", path, map[string]any{"maxUses": 3, "expectedMaxUses": 1, "expectedUsedCount": 0, "currentPassword": admin.password}, 200)
	auditRequest(t, admin, "DELETE", path, nil, 200)
	items := auditActions(t, admin, "targetId="+invite.ID, "invite.delete", "invite.update", "invite.update", "invite.create")
	if !slices.Equal(items[1].Fields, []string{"maxUses"}) || !slices.Equal(items[2].Fields, []string{"permissionGroupIds"}) {
		t.Fatalf("edit metadata: %+v", items)
	}
	assertAuditOmits(t, a, invite.Code, invite.Revision, admin.password, "private team")
}

func TestAdminAuditInviteBatch(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	const base = "/api/admin/registration-invites"
	var batch struct{ Items []RegistrationInvite }
	if code := admin.do("POST", base+"/batch", map[string]any{"count": 100, "maxUses": 1, "currentPassword": admin.password}, &batch); code != 201 || len(batch.Items) != 100 {
		t.Fatalf("batch status=%d", code)
	}
	var selection []map[string]string
	for _, item := range batch.Items {
		selection = append(selection, map[string]string{"id": item.ID, "revision": item.Revision})
	}
	payload := map[string]any{"currentPassword": admin.password, "items": selection}
	selection[0]["revision"] = batch.Items[1].Revision
	auditRequest(t, admin, "POST", base+"/revoke", payload, 409)
	auditActions(t, admin, "action=invite.revoke")
	selection[0]["revision"] = batch.Items[0].Revision
	auditRequest(t, admin, "POST", base+"/revoke", payload, 200)
	for _, action := range []string{"invite.create", "invite.revoke"} {
		page := readAuditPage(t, admin, "limit=100&action="+action)
		if len(page.Items) != 100 || page.NextCursor != "" {
			t.Fatalf("%s count=%d", action, len(page.Items))
		}
		for i, event := range page.Items {
			if event.TargetID != batch.Items[99-i].ID || event.CreatedAt != page.Items[0].CreatedAt {
				t.Fatalf("batch mismatch at %d", i)
			}
		}
	}
	assertAuditOmits(t, a, batch.Items[0].Code, batch.Items[99].Code, batch.Items[0].Revision)
}
