package pkg

import (
	"fmt"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/drivers"
)

// Publish pushes the publication id - every publication when id is empty -
// as an OCI image, under tagOverride instead of the configured tag when it
// is set. Unless noSync, the source packages are pulled first, each once,
// however many of the publications share it.
func Publish(appCtx *app.AppContext, id, tagOverride string, noSync bool) error {
	publications, err := selectPublications(appCtx.Settings, id)
	if err != nil {
		return err
	}
	if tagOverride != "" {
		for _, p := range publications {
			if p.GitTag {
				if err := app.CheckGitTaggable(tagOverride); err != nil {
					return fmt.Errorf("--tag: publication %q: %w", p.Id, err)
				}
			}
		}
	}

	if !noSync {
		for _, source := range sourcesOf(publications) {
			if err := Pull(appCtx, source); err != nil {
				return err
			}
		}
	}

	for _, p := range publications {
		tag := p.Tag
		if tagOverride != "" {
			tag = tagOverride
		}
		if err := publish(appCtx, p, tag); err != nil {
			return fmt.Errorf("publication %q: %w", p.Id, err)
		}
	}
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

// sourcesOf lists the packages publications are published from, each once,
// in the order they are first referenced.
func sourcesOf(publications []app.Publication) []string {
	var sources []string
	seen := map[string]bool{}
	for _, p := range publications {
		if !seen[p.From] {
			seen[p.From] = true
			sources = append(sources, p.From)
		}
	}
	return sources
}

func publish(appCtx *app.AppContext, p app.Publication, tag string) error {
	source, err := appCtx.Settings.GetPackage(p.From)
	if err != nil {
		return err
	}
	if err := RequireLocalMirror(source); err != nil {
		return err
	}

	// The git tag is checked before the image is pushed: a tag that already
	// names another commit would otherwise only fail after the image under
	// the same tag had been replaced.
	gitTag := drivers.GitTag{Remote: RemoteFor(*source), Name: p.GitTagName(tag)}
	if p.GitTag {
		if err := gitTag.Check(); err != nil {
			return err
		}
	}

	pusher, err := appCtx.Drivers.PusherFor("OCI")
	if err != nil {
		return err
	}
	user, password := appCtx.Settings.CredentialFor(p.To)
	digest, err := pusher.Push(drivers.PushRequest{
		Source:    RemoteFor(*source),
		Target:    drivers.Remote{URL: p.To, User: user, Password: password},
		TargetTag: tag,
		Filter:    p.Filter(),
	})
	if err != nil {
		return err
	}

	if p.GitTag {
		gitTag.Message = fmt.Sprintf("Published as %s:%s\n\n%s", p.To, tag, digest)
		if err := gitTag.Push(); err != nil {
			return err
		}
	}

	appCtx.Logger.Info().
		Str("publication", p.Id).
		Str("source", source.Id).
		Str("target", p.To).
		Str("tag", tag).
		Str("digest", digest.String()).
		Bool("git_tag", p.GitTag).
		Msg("published")
	return nil
}
