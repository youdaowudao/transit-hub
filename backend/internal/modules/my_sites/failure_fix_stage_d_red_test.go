package my_sites

import "testing"

func TestSiteRemovalExcludesMutationsOnlyForSelectedSite(t *testing.T) {
	service := NewService(nil, nil, nil)
	release, err := service.tryBeginConnectionCreation("user", "workspace", "site", "1", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.BeginSiteRemoval("user", "workspace", "site"); err == nil {
		t.Fatal("site removal overlapped an active import")
	}
	release()
	remove, err := service.BeginSiteRemoval("user", "workspace", "site")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.tryBeginConnectionCreation("user", "workspace", "site", "2", ""); err == nil {
		t.Fatal("same-site different group was not excluded")
	}
	if _, err := service.BeginSiteRemoval("user", "workspace", "site"); err == nil {
		t.Fatal("second deletion overlapped")
	}
	for _, target := range []connectionCreationTarget{{user: "other-user", workspace: "workspace", site: "site", group: "2"}, {user: "user", workspace: "other-workspace", site: "site", group: "2"}, {user: "user", workspace: "workspace", site: "other-site", group: "2"}} {
		release, err := service.tryBeginConnectionCreation(target.user, target.workspace, target.site, target.group, "")
		if err != nil {
			t.Fatal("unrelated import was blocked")
		}
		release()
	}
	remove()
	release, err = service.tryBeginConnectionCreation("user", "workspace", "site", "2", "")
	if err != nil {
		t.Fatal("site remained locked after removal returned")
	}
	release()
}
