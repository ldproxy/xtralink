package pkg

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/drivers"
)

// PublishOptions are what a single publish run decides beyond the
// configuration.
type PublishOptions struct {
	// Id selects one publication; empty means all of them.
	Id string
	// Tag replaces the configured tag.
	Tag string
	// AlsoTags, when not nil, replace the configured alsoTag lists.
	AlsoTags []string
	// NoSync publishes the existing local mirrors without pulling them.
	NoSync bool
	// SkipUnchanged pushes nothing for a publication whose content equals
	// what its image under Since was published with.
	SkipUnchanged bool
	// Since is the tag SkipUnchanged compares with; empty means the tag
	// being published.
	Since string
}

// Publish pushes the selected publications as OCI images. Unless
// opts.NoSync, the packages they are published from are pulled first,
// each once, however many publications and sources share it.
func Publish(appCtx *app.AppContext, opts PublishOptions) error {
	if opts.Since != "" && !opts.SkipUnchanged {
		return errors.New("--since only applies with --skip-unchanged")
	}
	if err := normalizeTags(&opts); err != nil {
		return err
	}
	publications, err := selectPublications(appCtx.Settings, opts.Id)
	if err != nil {
		return err
	}
	if opts.Tag != "" {
		for _, p := range publications {
			if p.GitTag {
				if err := app.CheckGitTaggable(opts.Tag); err != nil {
					return fmt.Errorf("--tag: publication %q: %w", p.Id, err)
				}
			}
		}
	}

	if !opts.NoSync {
		for _, packageId := range packagesOf(publications) {
			if err := Pull(appCtx, packageId); err != nil {
				return err
			}
		}
	}

	for _, p := range publications {
		if err := publish(appCtx, p, opts); err != nil {
			return fmt.Errorf("publication %q: %w", p.Id, err)
		}
	}
	return nil
}

// normalizeTags trims and checks the tags given on the command line, so
// that a bad one fails before anything is pulled or pushed.
func normalizeTags(opts *PublishOptions) error {
	opts.Tag = strings.TrimSpace(opts.Tag)
	if opts.Tag != "" {
		if err := app.CheckImageTag(opts.Tag); err != nil {
			return fmt.Errorf("--tag: %w", err)
		}
	}
	opts.Since = strings.TrimSpace(opts.Since)
	if opts.AlsoTags == nil {
		return nil
	}
	alsoTags := make([]string, len(opts.AlsoTags))
	for i, tag := range opts.AlsoTags {
		alsoTags[i] = strings.TrimSpace(tag)
		if err := app.CheckImageTag(alsoTags[i]); err != nil {
			return fmt.Errorf("--also-tag: %w", err)
		}
	}
	opts.AlsoTags = alsoTags
	return nil
}

func selectPublications(settings *app.Settings, id string) ([]app.Publication, error) {
	if id != "" {
		p, err := settings.GetPublication(id)
		if err != nil {
			return nil, err
		}
		return []app.Publication{*p}, nil
	}
	if len(settings.Publications) == 0 {
		return nil, fmt.Errorf("no publications configured")
	}
	return settings.Publications, nil
}

// packagesOf lists the packages publications are published from, each
// once, in the order they are first referenced.
func packagesOf(publications []app.Publication) []string {
	var packageIds []string
	seen := map[string]bool{}
	for _, p := range publications {
		for _, source := range p.Sources {
			if !seen[source.From] {
				seen[source.From] = true
				packageIds = append(packageIds, source.From)
			}
		}
	}
	return packageIds
}

func publish(appCtx *app.AppContext, p app.Publication, opts PublishOptions) error {
	tag := cmp.Or(opts.Tag, p.Tag)
	alsoTags := p.AlsoTag
	if opts.AlsoTags != nil {
		alsoTags = opts.AlsoTags
	}

	sources, err := contentSources(appCtx.Settings, p)
	if err != nil {
		return err
	}
	content, err := drivers.BuildLayer(sources)
	if err != nil {
		return err
	}
	defer content.Remove()

	pusher, err := appCtx.Drivers.PusherFor("OCI")
	if err != nil {
		return err
	}
	user, password := appCtx.Settings.CredentialFor(p.To)
	target := drivers.Remote{URL: p.To, User: user, Password: password}

	if opts.SkipUnchanged {
		since := cmp.Or(opts.Since, tag)
		published, err := pusher.PublishedContentDigest(target, since)
		if err != nil {
			return err
		}
		if published == content.ContentDigest {
			appCtx.Logger.Info().
				Str("publication", p.Id).
				Str("compared_with", p.To+":"+since).
				Str("content_digest", content.ContentDigest.String()).
				Msg("publication unchanged, nothing pushed")
			return nil
		}
	}

	// The git tags are checked before the image is pushed: a tag that
	// already names another commit would otherwise only fail after the
	// image under the same tag had been replaced.
	gitTags := gitTagsOf(appCtx.Settings, p, tag)
	for _, gitTag := range gitTags {
		if err := gitTag.Check(); err != nil {
			return err
		}
	}

	digest, err := pusher.Push(drivers.PushRequest{Content: content, Target: target, Tag: tag, AlsoTags: alsoTags})
	if err != nil {
		return err
	}

	for _, gitTag := range gitTags {
		gitTag.Message = fmt.Sprintf("Published as %s:%s\n\n%s", p.To, tag, digest)
		if err := gitTag.Push(); err != nil {
			return err
		}
	}

	appCtx.Logger.Info().
		Str("publication", p.Id).
		Str("target", p.To).
		Str("tag", tag).
		Strs("also_tags", alsoTags).
		Str("digest", digest.String()).
		Str("content_digest", content.ContentDigest.String()).
		Int("git_tags", len(gitTags)).
		Msg("published")
	return nil
}

func contentSources(settings *app.Settings, p app.Publication) ([]drivers.ContentSource, error) {
	var sources []drivers.ContentSource
	for i, source := range p.Sources {
		pkg, err := settings.GetPackage(source.From)
		if err != nil {
			return nil, err
		}
		if err := RequireLocalMirror(pkg); err != nil {
			return nil, err
		}
		sources = append(sources, drivers.ContentSource{
			Name:   fmt.Sprintf("source %d (%s)", i+1, source.From),
			Mirror: pkg.ResolvedLocalPath,
			Path:   filepath.FromSlash(source.Path),
			Filter: source.Filter(),
			Into:   source.Into,
		})
	}
	return sources, nil
}

// gitTagsOf lists the tags a publication with GitTag sets when published
// under tag: one per GIT package it is published from, on that package's
// pulled commit.
func gitTagsOf(settings *app.Settings, p app.Publication, tag string) []drivers.GitTag {
	if !p.GitTag {
		return nil
	}
	var tags []drivers.GitTag
	seen := map[string]bool{}
	for _, source := range p.Sources {
		pkg, err := settings.GetPackage(source.From)
		if err != nil || pkg.Type != "GIT" || seen[pkg.Id] {
			continue
		}
		seen[pkg.Id] = true
		tags = append(tags, drivers.GitTag{Remote: RemoteFor(*pkg), Name: p.GitTagName(tag)})
	}
	return tags
}
