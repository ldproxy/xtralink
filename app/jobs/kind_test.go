package jobs

import (
	"slices"
	"testing"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/jobs"
)

func TestGetKind_ReturnsTheRegisteredEntry(t *testing.T) {
	backend := &fakeBackend{}
	_ = backend.RegisterKind("sync", jobs.KindDefaults{Partials: []string{"sync"}})

	defaults, err := GetKind(&app.AppContext{Jobs: backend}, "sync")
	if err != nil || defaults == nil || defaults.Partials[0] != "sync" {
		t.Errorf("GetKind = %+v, %v, want sync's entry", defaults, err)
	}
	if defaults, err := GetKind(&app.AppContext{Jobs: backend}, "unknown"); err != nil || defaults != nil {
		t.Errorf("GetKind of an unregistered kind = %+v, %v, want nil", defaults, err)
	}
}

func TestListKinds_SortsAndFillsUnsetFieldsWithADash(t *testing.T) {
	exclusive := true
	exclusiveKey := "data-store"
	backend := &fakeBackend{}
	_ = backend.RegisterKind("upgrade", jobs.KindDefaults{Partials: []string{"upgrade"}, Exclusive: &exclusive, CarryOutputs: &[]string{"tried", "applied"}, ExclusiveKey: &exclusiveKey})
	_ = backend.RegisterKind("sync", jobs.KindDefaults{Partials: []string{"sync"}})

	views, err := ListKinds(&app.AppContext{Jobs: backend})
	if err != nil {
		t.Fatalf("ListKinds: %v", err)
	}
	want := []KindView{
		{Kind: "sync", Partials: "sync", Exclusive: "-", OnConflict: "-", CarryOutputs: "-", ExclusiveKey: "-"},
		{Kind: "upgrade", Partials: "upgrade", Exclusive: "true", OnConflict: "-", CarryOutputs: "tried,applied", ExclusiveKey: "data-store"},
	}
	if !slices.Equal(views, want) {
		t.Errorf("ListKinds = %+v, want %+v", views, want)
	}
}
