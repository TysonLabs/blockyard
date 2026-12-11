package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func addonFile(version string, loader Loader) AddonFile {
	return AddonFile{ProjectID: "Vebnzrzj", VersionID: version, Slug: "luckperms", Title: "LuckPerms", License: "MIT",
		VersionNumber: "5.5", Loader: loader, GameVersions: []string{"1.21.3", "1.21.4", "bad version!"},
		Filename: "LuckPerms-5.5.jar", SHA512: strings.Repeat("ab", 64), Size: 1500}
}

func askFor(t *testing.T, s *Store, version string, loader Loader) *AddonRequest {
	t.Helper()
	r, err := s.RequestAddon(context.Background(), Actor{Name: "kiddo"}, NewAddonRequest{
		AddonFile: addonFile(version, loader), Summary: "permissions\nplugin", Downloads: 10,
		URL: "https://cdn.modrinth.com/x.jar", Reason: "  for ranks\n on my server "})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAddons_RequestApproveUseRetire(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	acceptEULA(t, s, func(set *Settings) { set.AllowPartialChat = true })
	kid, parent := Actor{Name: "kiddo"}, Actor{Name: "dana"}

	r := askFor(t, s, "ver00001", LoaderPaper)
	if r.Status != "pending" || r.Reason != "for ranks on my server" || r.Summary != "permissions plugin" || len(r.GameVersions) != 2 {
		t.Fatalf("request = %+v", r)
	}
	// The same version cannot be asked for twice while it waits.
	if _, err := s.RequestAddon(ctx, kid, NewAddonRequest{AddonFile: addonFile("ver00001", LoaderPaper), URL: "https://cdn.modrinth.com/x.jar", Reason: "again"}); !errors.Is(err, ErrAlreadyAsked) {
		t.Fatalf("second request = %v", err)
	}
	// The file the parent's download measured must be the one asked for.
	if _, err := s.ApproveAddonRequest(ctx, parent, r.ID, strings.Repeat("cd", 64), r.Size); !errors.Is(err, ErrBadAddon) {
		t.Fatalf("approve with another checksum = %v", err)
	}
	if _, err := s.ApproveAddonRequest(ctx, parent, r.ID, r.SHA512, r.Size+1); !errors.Is(err, ErrBadAddon) {
		t.Fatalf("approve with another size = %v", err)
	}
	a, err := s.ApproveAddonRequest(ctx, parent, r.ID, r.SHA512, r.Size)
	if err != nil || a.ApprovedBy != "dana" || a.Loader != LoaderPaper {
		t.Fatalf("approve = %+v, %v", a, err)
	}
	if _, err := s.ApproveAddonRequest(ctx, parent, r.ID, r.SHA512, r.Size); !errors.Is(err, ErrNotPending) {
		t.Fatalf("second approve = %v", err)
	}
	if err := s.DeclineAddonRequest(ctx, parent, r.ID); !errors.Is(err, ErrNotPending) {
		t.Fatalf("decline after approve = %v", err)
	}
	if _, err := s.RequestAddon(ctx, kid, NewAddonRequest{AddonFile: addonFile("ver00001", LoaderPaper), URL: "https://cdn.modrinth.com/x.jar", Reason: "again"}); !errors.Is(err, ErrAlreadyInLibrary) {
		t.Fatalf("request for a library version = %v", err)
	}

	paper, err := s.CreateServer(ctx, kid, input("Paper one"))
	if err != nil {
		t.Fatal(err)
	}
	in := input("Fabric one")
	in.Kind = KindFabric
	fabric, err := s.CreateServer(ctx, kid, in)
	if err != nil {
		t.Fatal(err)
	}
	in = input("Plain")
	in.Kind = KindVanilla
	vanilla, err := s.CreateServer(ctx, kid, in)
	if err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []*Server{fabric, vanilla} {
		if err := s.AddServerAddon(ctx, kid, wrong.ID, a.ID); !errors.Is(err, ErrWrongLoader) {
			t.Fatalf("paper plugin on a %s server = %v", wrong.Kind, err)
		}
	}
	if err := s.AddServerAddon(ctx, kid, paper.ID, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an add-on that is not in the library = %v", err)
	}
	for i := 0; i < 2; i++ { // adding twice is one add
		if err := s.AddServerAddon(ctx, kid, paper.ID, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	on, err := s.ServerAddons(ctx, paper.ID)
	if err != nil || len(on) != 1 || on[0].ContainerName() != "by1-LuckPerms-5.5.jar" {
		t.Fatalf("server add-ons = %+v, %v", on, err)
	}

	// Taking it out of the library takes it off every server.
	if err := s.RetireAddon(ctx, parent, a.ID); err != nil {
		t.Fatal(err)
	}
	if on, _ := s.ServerAddons(ctx, paper.ID); len(on) != 0 {
		t.Fatalf("server still has a retired add-on: %+v", on)
	}
	if err := s.AddServerAddon(ctx, kid, paper.ID, a.ID); !errors.Is(err, ErrAddonRetired) {
		t.Fatalf("adding a retired add-on = %v", err)
	}
	if lib, _ := s.ListAddons(ctx); len(lib) != 0 {
		t.Fatalf("library after retire: %+v", lib)
	}

	want := []string{"addon.request", "addon.approve", "server.addon_add", "addon.retire"}
	rows, _, err := s.ListAudit(ctx, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, row := range rows {
		seen[row.Action]++
	}
	for _, w := range want {
		if seen[w] != 1 {
			t.Errorf("audit rows for %s = %d, want 1", w, seen[w])
		}
	}
}

func TestAddons_RefusesWhatCannotBeUsed(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	kid := Actor{Name: "kiddo"}
	cases := map[string]func(*NewAddonRequest){
		"path in the file name":  func(r *NewAddonRequest) { r.Filename = "../../etc/x.jar" },
		"comma in the file name": func(r *NewAddonRequest) { r.Filename = "a,b.jar" },
		"space in the file name": func(r *NewAddonRequest) { r.Filename = "a b.jar" },
		"not a jar":              func(r *NewAddonRequest) { r.Filename = "run.sh" },
		"short checksum":         func(r *NewAddonRequest) { r.SHA512 = "abcd" },
		"upper-case checksum":    func(r *NewAddonRequest) { r.SHA512 = strings.Repeat("AB", 64) },
		"too large":              func(r *NewAddonRequest) { r.Size = MaxAddonBytes + 1 },
		"no size":                func(r *NewAddonRequest) { r.Size = 0 },
		"bad loader":             func(r *NewAddonRequest) { r.Loader = "forge" },
		"bad version id":         func(r *NewAddonRequest) { r.VersionID = "../x" },
		"no title":               func(r *NewAddonRequest) { r.Title = " \n " },
	}
	for name, change := range cases {
		in := NewAddonRequest{AddonFile: addonFile("ver00002", LoaderPaper), URL: "https://cdn.modrinth.com/x.jar", Reason: "because"}
		change(&in)
		if _, err := s.RequestAddon(ctx, kid, in); !errors.Is(err, ErrBadAddon) {
			t.Errorf("%s: %v, want ErrBadAddon", name, err)
		}
	}
	// The limit counts characters, as the form's maxlength does.
	if _, err := s.RequestAddon(ctx, kid, NewAddonRequest{AddonFile: addonFile("ver00009", LoaderPaper), URL: "https://cdn.modrinth.com/x.jar", Reason: strings.Repeat("é", 300)}); err != nil {
		t.Errorf("a reason of 300 characters: %v", err)
	}
	for _, reason := range []string{"", "   ", strings.Repeat("x", 301)} {
		in := NewAddonRequest{AddonFile: addonFile("ver00002", LoaderPaper), URL: "https://cdn.modrinth.com/x.jar", Reason: reason}
		if _, err := s.RequestAddon(ctx, kid, in); !errors.Is(err, ErrBadReason) {
			t.Errorf("reason %q: %v, want ErrBadReason", reason, err)
		}
	}
	r := askFor(t, s, "ver00003", LoaderFabric)
	if err := s.DeclineAddonRequest(ctx, Actor{Name: "dana"}, r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApproveAddonRequest(ctx, Actor{Name: "dana"}, r.ID, r.SHA512, r.Size); !errors.Is(err, ErrNotPending) {
		t.Fatalf("approve after decline = %v", err)
	}
	// A declined version can be asked for again.
	askFor(t, s, "ver00003", LoaderFabric)
}

func TestServerAddons_FiltersAssociationsAfterServerKindChanges(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	acceptEULA(t, s, func(set *Settings) { set.AllowPartialChat = true })
	kid, parent := Actor{Name: "kiddo"}, Actor{Name: "dana"}

	r := askFor(t, s, "ver00004", LoaderPaper)
	a, err := s.ApproveAddonRequest(ctx, parent, r.ID, r.SHA512, r.Size)
	if err != nil {
		t.Fatal(err)
	}
	sv, err := s.CreateServer(ctx, kid, input("Changes type"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddServerAddon(ctx, kid, sv.ID, a.ID); err != nil {
		t.Fatal(err)
	}

	in := input("Changes type")
	in.Kind = KindFabric
	if _, err := s.UpdateServer(ctx, kid, sv.ID, in); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ServerAddons(ctx, sv.ID); err != nil || len(got) != 0 {
		t.Fatalf("Fabric server got its old Paper add-on: %+v, %v", got, err)
	}
}
