package pkg

import (
	"cmp"
	"errors"
	"slices"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/drivers"
)

const StatusUnpublished = "unpublished"

// PublicationStatus compares a publication's content, as its local mirrors
// hold it, with the image it was last published as.
type PublicationStatus struct {
	Id     string `json:"id"`
	Status string `json:"status"`
	// Version is that of the image under ComparedWith.
	Version string `json:"version,omitempty"`
	// OutdatedSources are the source packages whose remote has new content
	// since their last pull (s. Status), so the mirrors are behind.
	OutdatedSources []string `json:"outdatedSources,omitempty"`
	To              string   `json:"to"`
	ComparedWith    string   `json:"comparedWith,omitempty"`
	PublishedDigest string   `json:"publishedDigest,omitempty"`
	LocalDigest     string   `json:"localDigest,omitempty"`
	Error           string   `json:"error,omitempty"`
}

// NeedsPush tells whether a pub push, which pulls first, would publish
// something new.
func (s PublicationStatus) NeedsPush() bool {
	return s.Status == StatusChanged || s.Status == StatusUnpublished || len(s.OutdatedSources) > 0
}

// PublicationStatuses reports, for all publications or only id, whether
// pub push would publish something new, without pulling or pushing. since
// replaces the tag each publication is compared with.
func PublicationStatuses(appCtx *app.AppContext, id, since string) ([]PublicationStatus, error) {
	publications, err := selectPublications(appCtx.Settings, id)
	if err != nil {
		return nil, err
	}
	pusher, err := appCtx.Drivers.PusherFor("OCI")
	if err != nil {
		return nil, err
	}

	packageStatuses := map[string]PackageStatus{}
	var statuses []PublicationStatus
	for _, p := range publications {
		s := PublicationStatus{Id: p.Id, To: p.To, ComparedWith: comparedTag(p, since)}
		if err := publicationStatus(appCtx, pusher, p, &s, packageStatuses); err != nil {
			s.Status = StatusError
			s.Error = err.Error()
		}
		statuses = append(statuses, s)
	}
	return statuses, nil
}

// comparedTag is the tag pub push compares with to skip unchanged content,
// or would if skipping were on.
func comparedTag(p app.Publication, since string) string {
	if since != "" {
		return since
	}
	if p.AutoTag {
		return latestTag
	}
	return cmp.Or(p.Since, p.Tag)
}

func publicationStatus(appCtx *app.AppContext, pusher drivers.PushDriver, p app.Publication, s *PublicationStatus, packageStatuses map[string]PackageStatus) error {
	for _, source := range p.Sources {
		status, known := packageStatuses[source.From]
		if !known {
			pkg, err := appCtx.Settings.GetPackage(source.From)
			if err != nil {
				return err
			}
			status = statusOf(appCtx.Drivers, RemoteFor(*pkg))
			packageStatuses[source.From] = status
		}
		if status.Status == StatusError {
			return errors.New(status.Error)
		}
		if status.Status != StatusUpToDate && !slices.Contains(s.OutdatedSources, source.From) {
			s.OutdatedSources = append(s.OutdatedSources, source.From)
		}
	}

	if s.ComparedWith == "" {
		return errors.New("no tag to compare with: set since or tag in the config, or pass --since")
	}
	sources, err := contentSources(appCtx.Settings, p)
	if err != nil {
		return err
	}
	local, err := drivers.ContentDigest(sources)
	if err != nil {
		return err
	}
	s.LocalDigest = local.String()

	user, password := appCtx.Settings.CredentialFor(p.To)
	published, err := pusher.Published(drivers.Remote{URL: p.To, User: user, Password: password}, s.ComparedWith)
	if err != nil {
		return err
	}
	s.Version = published.Version
	s.PublishedDigest = published.ContentDigest.String()

	switch {
	case published == drivers.PublishedImage{}:
		s.Status = StatusUnpublished
	case published.ContentDigest == local:
		s.Status = StatusUpToDate
	default:
		s.Status = StatusChanged
	}
	return nil
}
