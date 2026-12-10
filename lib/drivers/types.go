package drivers

import "github.com/opencontainers/go-digest"

type Remote struct {
	Type     string
	ID       string
	URL      string
	Tag      string
	User     string
	Password string
	Path     string
	// Format is how an OCI package is pulled (s. OCIFormats); empty means
	// OCIFormatXtrapkg.
	Format            string
	ResolvedLocalPath string
	// ManifestPath is where the content of the local mirror is recorded
	// after each pull and push (s. Manifest). With it, SyncBack carries only
	// the changes made to the mirror; without it, SyncBack mirrors the whole
	// local directory, deleting whatever else the remote holds.
	ManifestPath string
	// Filter restricts what lands in the local mirror (s. PruneMirror).
	Filter Filter
}

type PushRequest struct {
	// Content is what is published (s. BuildLayer).
	Content *Layer
	Target  Remote
	Tag     string
	// AlsoTags are more tags for what is published, besides Tag.
	AlsoTags []string
}

// PublishedImage is what a published image records about itself. A field
// is empty where the image records nothing.
type PublishedImage struct {
	// ContentDigest is the Layer.ContentDigest it was built from.
	ContentDigest digest.Digest
	// Version is the tag it was published under.
	Version string
}
