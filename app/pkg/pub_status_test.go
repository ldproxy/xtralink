package pkg

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func (f autoTagFixture) pubStatus(t *testing.T) PublicationStatus {
	t.Helper()
	uploads := f.registry.ManifestUploads() + f.registry.BlobUploads()
	statuses, err := PublicationStatuses(f.appCtx, "pub", "")
	if err != nil {
		t.Fatalf("PublicationStatuses: %v", err)
	}
	if f.registry.ManifestUploads()+f.registry.BlobUploads() != uploads {
		t.Error("status pushed")
	}
	if len(statuses) != 1 {
		t.Fatalf("statuses = %+v, want one", statuses)
	}
	return statuses[0]
}

func TestPubStatus_FollowsSourcesAndReleases(t *testing.T) {
	f := newAutoTagFixture(t, "")
	december := on(2026, time.December, 10)
	if err := Pull(f.appCtx, "configs"); err != nil {
		t.Fatal(err)
	}

	s := f.pubStatus(t)
	if s.Status != StatusUnpublished || s.Version != "" || s.ComparedWith != "latest" || !s.NeedsPush() {
		t.Errorf("before the first release: %+v, want unpublished, compared with latest", s)
	}

	f.release(t, december)
	s = f.pubStatus(t)
	if s.Status != StatusUpToDate || s.Version != "2026.12.100" || s.OutdatedSources != nil || s.NeedsPush() {
		t.Errorf("after a release: %+v, want up-to-date at 2026.12.100", s)
	}
	if s.LocalDigest == "" || s.LocalDigest != s.PublishedDigest {
		t.Errorf("digests: local %q, published %q; want equal", s.LocalDigest, s.PublishedDigest)
	}

	f.change(t, "changed")
	s = f.pubStatus(t)
	if s.Status != StatusUpToDate || !slices.Equal(s.OutdatedSources, []string{"configs"}) || !s.NeedsPush() {
		t.Errorf("after a change not yet pulled: %+v, want the mirror up-to-date and configs outdated", s)
	}

	if err := Pull(f.appCtx, "configs"); err != nil {
		t.Fatal(err)
	}
	s = f.pubStatus(t)
	if s.Status != StatusChanged || s.OutdatedSources != nil || s.Version != "2026.12.100" {
		t.Errorf("after pulling the change: %+v, want changed against 2026.12.100", s)
	}
}

func TestPubStatus_ReportsWhatCannotBeChecked(t *testing.T) {
	f := newAutoTagFixture(t, "")

	s := f.pubStatus(t)
	if s.Status != StatusError || !strings.Contains(s.Error, "pull it first") || !slices.Equal(s.OutdatedSources, []string{"configs"}) {
		t.Errorf("without a mirror: %+v, want an error naming the pull, configs outdated", s)
	}

	if _, err := PublicationStatuses(f.appCtx, "nope", ""); err == nil {
		t.Error("status of an unknown publication succeeded")
	}
}

func TestPubStatus_ComparesWithSinceElseTheTag(t *testing.T) {
	f := newSkipFixture(t)
	appCtx, _ := newAppContext(t, f.config)
	f.publishTraffic(t, appCtx, PublishOptions{})
	status := func(since string) PublicationStatus {
		t.Helper()
		statuses, err := PublicationStatuses(appCtx, "pub", since)
		if err != nil {
			t.Fatal(err)
		}
		return statuses[0]
	}

	if s := status(""); s.ComparedWith != "1.0" || s.Status != StatusUpToDate || s.Version != "1.0" {
		t.Errorf("without since: %+v, want up-to-date against the tag 1.0", s)
	}
	if s := status("2.0"); s.ComparedWith != "2.0" || s.Status != StatusUnpublished {
		t.Errorf("since 2.0: %+v, want unpublished", s)
	}
}

func TestPubStatus_NeedsATagToCompareWith(t *testing.T) {
	f := newSkipFixture(t)
	appCtx, _ := newAppContext(t, strings.Replace(f.config, "    tag: \"1.0\"\n", "", 1))
	if err := Pull(appCtx, "configs"); err != nil {
		t.Fatal(err)
	}

	statuses, err := PublicationStatuses(appCtx, "pub", "")
	if err != nil {
		t.Fatal(err)
	}
	if s := statuses[0]; s.Status != StatusError || !strings.Contains(s.Error, "no tag to compare with") {
		t.Errorf("without tag or since: %+v, want an error", s)
	}
}
