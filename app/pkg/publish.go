package pkg

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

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
	// what its image under Since was published with. It adds to a
	// publication's configured skipUnchanged, it cannot turn it off.
	SkipUnchanged bool
	// Since replaces the configured since: the tag SkipUnchanged compares
	// with. Empty for both means the tag being published.
	Since string
	// DryRun runs every check a publish runs but pushes nothing: no image,
	// no tag, no git tag. Stdout receives "<publication id> push <version>"
	// or "<publication id> skip" instead.
	DryRun bool
	// Now is the clock autoTag takes the month of a release from; nil
	// means time.Now.
	Now func() time.Time
	// Stdout receives "<publication id> <version>" for every publication
	// pushed; nil means nowhere.
	Stdout io.Writer
}

// Publish pushes the selected publications as OCI images. Unless
// opts.NoSync, the packages they are published from are pulled first,
// each once, however many publications and sources share it.
func Publish(appCtx *app.AppContext, opts PublishOptions) error {
	if err := normalizeTags(&opts); err != nil {
		return err
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	publications, err := selectPublications(appCtx.Settings, opts.Id)
	if err != nil {
		return err
	}
	for _, p := range publications {
		if p.AutoTag && opts.Id == "" {
			logOptionsAutoTagIgnores(appCtx, p, opts)
			continue
		}
		if err := checkOptionsFor(p, opts); err != nil {
			return fmt.Errorf("publication %q: %w", p.Id, err)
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

// checkOptionsFor refuses, before anything is pulled or pushed, what
// publishing p with opts could not do.
func checkOptionsFor(p app.Publication, opts PublishOptions) error {
	if p.AutoTag {
		if decided := optionsAutoTagDecides(opts); len(decided) > 0 {
			return fmt.Errorf("%s cannot be used with autoTag, which computes the version and compares with latest", strings.Join(decided, ", "))
		}
		return nil
	}
	tag := cmp.Or(opts.Tag, p.Tag)
	if tag == "" {
		return errors.New("no tag: set tag in the config or pass --tag")
	}
	if opts.Since != "" && !opts.SkipUnchanged && !p.SkipsUnchanged() {
		return errors.New("--since only applies with --skip-unchanged")
	}
	if p.GitTag && opts.Tag != "" {
		if err := app.CheckGitTaggable(opts.Tag); err != nil {
			return fmt.Errorf("--tag: %w", err)
		}
	}
	return nil
}

func optionsAutoTagDecides(opts PublishOptions) []string {
	var decided []string
	if opts.Tag != "" {
		decided = append(decided, "--tag")
	}
	if opts.Since != "" {
		decided = append(decided, "--since")
	}
	if opts.SkipUnchanged {
		decided = append(decided, "--skip-unchanged")
	}
	return decided
}

// logOptionsAutoTagIgnores is for publishing all publications, where the
// options are meant for the others and must not stop the autoTag ones.
func logOptionsAutoTagIgnores(appCtx *app.AppContext, p app.Publication, opts PublishOptions) {
	if ignored := optionsAutoTagDecides(opts); len(ignored) > 0 {
		appCtx.Logger.Info().
			Str("publication", p.Id).
			Strs("ignored", ignored).
			Msg("autoTag publication ignores options it decides itself")
	}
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
	alsoTags := alsoTagsFor(p, opts)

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

	var published drivers.PublishedImage
	if since, skipsUnchanged := unchangedComparison(p, opts, tag); skipsUnchanged {
		published, err = pusher.Published(target, since)
		if err != nil {
			return err
		}
		if published.ContentDigest == content.ContentDigest {
			appCtx.Logger.Info().
				Str("publication", p.Id).
				Str("compared_with", p.To+":"+since).
				Str("version", published.Version).
				Str("content_digest", content.ContentDigest.String()).
				Msg("publication unchanged, nothing pushed")
			if opts.DryRun {
				printResult(appCtx, opts.Stdout, p.Id, "skip")
			}
			return nil
		}
	}

	if p.AutoTag {
		existingTags, err := pusher.Tags(target)
		if err != nil {
			return err
		}
		tag = nextCalver(existingTags, opts.Now()).String()
		existing, err := pusher.TagDigest(target, tag)
		if err != nil {
			return err
		}
		if existing != "" {
			return fmt.Errorf("tag %s already exists in %s (another run, or pushed by hand); nothing pushed", tag, p.To)
		}
	}

	// The git tags are checked before the image is pushed: a tag that
	// already names another commit would otherwise only fail after the
	// image under the same tag had been replaced.
	gitTags, err := gitTagsOf(appCtx.Settings, p, tag)
	if err != nil {
		return err
	}
	for _, gitTag := range gitTags {
		if err := gitTag.Check(); err != nil {
			return err
		}
	}

	if opts.DryRun {
		printResult(appCtx, opts.Stdout, p.Id, "push", tag)
		return nil
	}

	indexDigest, err := pusher.Push(drivers.PushRequest{
		Content:  content,
		Target:   target,
		Tag:      tag,
		AlsoTags: alsoTags,
		Labels:   imageLabels(appCtx, p),
		Created:  opts.Now(),
	})
	if err != nil {
		return err
	}
	if p.AutoTag {
		if err := checkStillOurs(pusher, target, indexDigest, tag, latestTag); err != nil {
			return err
		}
	}

	for _, gitTag := range gitTags {
		gitTag.Message = fmt.Sprintf("Published as %s:%s\n\n%s", p.To, tag, indexDigest)
		if err := gitTag.Push(); err != nil {
			return err
		}
	}

	appCtx.Logger.Info().
		Str("publication", p.Id).
		Str("target", p.To).
		Str("tag", tag).
		Strs("also_tags", alsoTags).
		Str("digest", indexDigest.String()).
		Str("content_digest", content.ContentDigest.String()).
		Int("git_tags", len(gitTags)).
		Msg("published")
	printResult(appCtx, opts.Stdout, p.Id, tag)
	return nil
}

// printResult writes one line of publish's result. The release is out, or
// the dry run decided, by now: a lost line must not fail it or stop the
// publications after it.
func printResult(appCtx *app.AppContext, stdout io.Writer, fields ...string) {
	if _, err := fmt.Fprintln(stdout, strings.Join(fields, " ")); err != nil {
		appCtx.Logger.Error().Err(err).Strs("result", fields).Msg("could not print the publish result")
	}
}

// checkStillOurs catches what the existing-tag guard cannot: a parallel run
// that pushed the same version, or moved latest, between that check and our
// push. No registry offers a lock to rule this out.
func checkStillOurs(pusher drivers.PushDriver, target drivers.Remote, ours digest.Digest, tags ...string) error {
	for _, tag := range tags {
		current, err := pusher.TagDigest(target, tag)
		if err != nil {
			return err
		}
		if current != ours {
			return fmt.Errorf("%s:%s points at %s, not at the image just pushed (%s): another run published at the same time; check the tags before publishing again", target.URL, tag, current, ours)
		}
	}
	return nil
}

func unchangedComparison(p app.Publication, opts PublishOptions, tag string) (since string, skipsUnchanged bool) {
	if p.AutoTag {
		return latestTag, true
	}
	return cmp.Or(opts.Since, p.Since, tag), opts.SkipUnchanged || p.SkipsUnchanged()
}

const latestTag = "latest"

// imageLabels are the OCI labels of p's image. Empty values are left out:
// a label without a value only clutters what a registry shows.
func imageLabels(appCtx *app.AppContext, p app.Publication) map[string]string {
	settings := appCtx.Settings.General.Publish
	labels := map[string]string{
		ocispec.AnnotationTitle:       cmp.Or(p.Title, p.Id),
		ocispec.AnnotationDescription: p.Description,
		ocispec.AnnotationVendor:      settings.Vendor,
		ocispec.AnnotationLicenses:    settings.Licenses,
		ocispec.AnnotationRevision:    revisionOf(appCtx, p),
	}
	maps.DeleteFunc(labels, func(_, value string) bool { return value == "" })
	return labels
}

// revisionOf is the commit p's GIT sources were pulled at, or "" when they
// were pulled at different commits or p has none. The label is only worth
// its name when it identifies one commit.
func revisionOf(appCtx *app.AppContext, p app.Publication) string {
	commits := map[string]bool{}
	for _, source := range p.Sources {
		pkg, err := appCtx.Settings.GetPackage(source.From)
		if err != nil || pkg.Type != "GIT" {
			continue
		}
		commit, err := drivers.PulledCommit(RemoteFor(*pkg))
		if err != nil {
			appCtx.Logger.Warn().Err(err).Str("publication", p.Id).Msg("image gets no revision label")
			return ""
		}
		commits[commit] = true
	}
	if len(commits) != 1 {
		return ""
	}
	return slices.Collect(maps.Keys(commits))[0]
}

func alsoTagsFor(p app.Publication, opts PublishOptions) []string {
	alsoTags := p.AlsoTag
	if opts.AlsoTags != nil {
		alsoTags = opts.AlsoTags
	}
	if p.AutoTag {
		return withLatestFirst(alsoTags)
	}
	return alsoTags
}

func withLatestFirst(tags []string) []string {
	withLatest := []string{latestTag}
	for _, tag := range tags {
		if tag != latestTag {
			withLatest = append(withLatest, tag)
		}
	}
	return withLatest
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
// under tag: one per repository of its GIT packages, on the commit they
// were pulled at. Packages from the same repository share that one tag,
// so they must have been pulled at the same commit.
func gitTagsOf(settings *app.Settings, p app.Publication, tag string) ([]drivers.GitTag, error) {
	if !p.GitTag {
		return nil, nil
	}
	type taggedPackage struct{ id, commit string }
	taggedRepositories := map[string]taggedPackage{}
	var tags []drivers.GitTag
	for _, source := range p.Sources {
		pkg, err := settings.GetPackage(source.From)
		if err != nil {
			return nil, err
		}
		if pkg.Type != "GIT" {
			continue
		}
		gitTag := drivers.GitTag{Remote: RemoteFor(*pkg), Name: p.GitTagName(tag)}
		commit, err := gitTag.PulledCommit()
		if err != nil {
			return nil, err
		}

		repository := sameRepositoryKey(pkg.URL)
		earlier, tagged := taggedRepositories[repository]
		switch {
		case !tagged:
			taggedRepositories[repository] = taggedPackage{id: pkg.Id, commit: commit}
			tags = append(tags, gitTag)
		case earlier.commit != commit:
			return nil, fmt.Errorf("git tag %q cannot name both commits of %s: package %q was pulled at %s, package %q at %s",
				gitTag.Name, pkg.URL, earlier.id, earlier.commit, pkg.Id, commit)
		}
	}
	return tags, nil
}

// sameRepositoryKey is equal for the URLs of one repository, written with
// or without a trailing slash or ".git".
func sameRepositoryKey(url string) string {
	return strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(url), "/"), ".git")
}
