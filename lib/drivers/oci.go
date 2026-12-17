package drivers

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/rs/zerolog"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content"
	orasfile "oras.land/oras-go/v2/content/file"
	"oras.land/oras-go/v2/errdef"
	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/credentials"
	"oras.land/oras-go/v2/registry/remote/errcode"
	"oras.land/oras-go/v2/registry/remote/retry"
)

const xtrapkgMediaType = "application/vnd.iide.xtrapkg"

// dockerManifestListMediaType is the docker counterpart of an OCI index,
// which images on docker registries are still published as.
const dockerManifestListMediaType = "application/vnd.docker.distribution.manifest.list.v2+json"

type ociDriver struct{ logger zerolog.Logger }

type imagePart struct {
	Descriptor ocispec.Descriptor
	Blob       []byte
}

func NewOCIDriver(logger zerolog.Logger) *ociDriver {
	return &ociDriver{logger: logger}
}

func (d *ociDriver) Sync(remote Remote) error {
	repoRef, reference, err := parseOCIRepositoryAndReference(remote.URL, remote.Tag)
	if err != nil {
		return err
	}
	user := strings.TrimSpace(remote.User)
	password := strings.TrimSpace(remote.Password)

	repo, err := remoteRepository(repoRef, user, password)
	if err != nil {
		return err
	}

	ctx := context.Background()
	var content string
	switch remote.Format {
	case "", OCIFormatXtrapkg:
		content, err = d.syncXtrapkg(ctx, repo, repoRef, reference)
	case OCIFormatArtifact, OCIFormatImage:
		content, err = d.syncUnpacked(ctx, repo, repoRef, reference, remote.Format)
	default:
		err = fmt.Errorf("unknown oci format %q (allowed: %s)", remote.Format, strings.Join(OCIFormats, ", "))
	}
	if err != nil {
		return err
	}

	sourcePath, err := resolveSubdir(content, remote.Path)
	if err != nil {
		return err
	}

	if err := syncPathMirror(sourcePath, remote.ResolvedLocalPath); err != nil {
		return fmt.Errorf("could not mirror oci cache to target (%s -> %s): %w", sourcePath, remote.ResolvedLocalPath, err)
	}

	d.logger.Info().
		Str("repository", repoRef).
		Str("reference", reference).
		Str("path", strings.TrimSpace(remote.Path)).
		Str("target", remote.ResolvedLocalPath).
		Msg("synced oci artifact")
	return nil
}

// Revision is the digest Sync compares its cache with: the first layer's
// for xtrapkg, the platform manifest's for artifact and image.
func (d *ociDriver) Revision(remote Remote) (string, error) {
	repoRef, reference, err := parseOCIRepositoryAndReference(remote.URL, remote.Tag)
	if err != nil {
		return "", err
	}
	repo, err := remoteRepository(repoRef, strings.TrimSpace(remote.User), strings.TrimSpace(remote.Password))
	if err != nil {
		return "", err
	}
	choose := anyManifestForThisArch
	if remote.Format == OCIFormatImage {
		choose = linuxManifestForThisArch
	}
	manifest, manifestRaw, err := fetchManifest(context.Background(), repo, reference, choose)
	if err != nil {
		return "", fmt.Errorf("could not fetch oci manifest %s:%s: %w", repoRef, reference, err)
	}

	switch remote.Format {
	case "", OCIFormatXtrapkg:
		if len(manifest.Layers) == 0 {
			return "", fmt.Errorf("oci manifest has no layers")
		}
		return manifest.Layers[0].Digest.String(), nil
	case OCIFormatArtifact, OCIFormatImage:
		return digest.FromBytes(manifestRaw).String(), nil
	default:
		return "", fmt.Errorf("unknown oci format %q (allowed: %s)", remote.Format, strings.Join(OCIFormats, ", "))
	}
}

// syncXtrapkg pulls the xtrapkg image at reference into the cache and
// returns the directory holding its content.
func (d *ociDriver) syncXtrapkg(ctx context.Context, repo oras.ReadOnlyTarget, repoRef, reference string) (string, error) {
	manifest, manifestRaw, err := fetchManifest(ctx, repo, reference, anyManifestForThisArch)
	if err != nil {
		return "", fmt.Errorf("could not fetch oci manifest %s:%s: %w", repoRef, reference, err)
	}

	if err := validateArtifactType(manifest.ArtifactType); err != nil {
		return "", err
	}
	if len(manifest.Layers) == 0 {
		return "", fmt.Errorf("oci manifest has no layers")
	}
	// The first layer carries the whole package: a zip in older images, a
	// gzipped tar in the ones Push builds.
	firstLayer := manifest.Layers[0]
	extract, ok := layerExtractors[firstLayer.MediaType]
	if !ok {
		return "", fmt.Errorf("first layer mediaType must be %s or archive/zip, got: %s", ocispec.MediaTypeImageLayerGzip, firstLayer.MediaType)
	}

	cacheRoot := filepath.Join(os.TempDir(), "xtralink-cache", "oci", hashStringOCI(repoRef+"|"+reference))
	layerDigestState := filepath.Join(cacheRoot, ".layer-digest")
	manifestState := filepath.Join(cacheRoot, "manifest.json")
	cacheLayer := filepath.Join(cacheRoot, "layer")
	cacheExtracted := filepath.Join(cacheRoot, "data")

	cacheFresh := ociCacheHasLayerDigest(layerDigestState, firstLayer.Digest.String())
	if _, err := os.Stat(cacheExtracted); os.IsNotExist(err) {
		cacheFresh = false
	}

	if !cacheFresh {
		if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
			return "", fmt.Errorf("could not create oci cache root (%s): %w", cacheRoot, err)
		}

		layerRC, err := repo.Fetch(ctx, firstLayer)
		if err != nil {
			return "", fmt.Errorf("could not fetch oci layer %s: %w", firstLayer.Digest, err)
		}
		if err := writeReaderToFile(layerRC, cacheLayer); err != nil {
			layerRC.Close()
			return "", fmt.Errorf("could not write oci layer (%s): %w", cacheLayer, err)
		}
		layerRC.Close()

		if err := os.RemoveAll(cacheExtracted); err != nil {
			return "", fmt.Errorf("could not clear oci cache dir (%s): %w", cacheExtracted, err)
		}
		if err := extract(cacheLayer, cacheExtracted); err != nil {
			return "", fmt.Errorf("could not extract oci layer: %w", err)
		}

		if err := os.WriteFile(layerDigestState, []byte(firstLayer.Digest.String()), 0o644); err != nil {
			return "", fmt.Errorf("could not write oci cache layer digest state (%s): %w", layerDigestState, err)
		}
		if err := os.WriteFile(manifestState, manifestRaw, 0o644); err != nil {
			return "", fmt.Errorf("could not write oci manifest cache (%s): %w", manifestState, err)
		}
		d.logger.Info().
			Str("repository", repoRef).
			Str("reference", reference).
			Str("cache_root", cacheRoot).
			Msg("refreshed oci cache")
	} else {
		d.logger.Debug().
			Str("repository", repoRef).
			Str("reference", reference).
			Msg("oci cache unchanged")
	}

	return cacheExtracted, nil
}

// Push publishes push.Content as an index over an amd64 and an arm64 image,
// both carrying that one layer, tagged push.Tag and each of push.AlsoTags.
// It returns the digest of the index.
func (d *ociDriver) Push(push PushRequest) (digest.Digest, error) {
	repository, err := normalizeOCIRepository(push.Target.URL)
	if err != nil {
		return "", err
	}
	if repository == "" {
		return "", fmt.Errorf("oci push repository is empty")
	}

	tag := strings.TrimSpace(push.Tag)
	if tag == "" {
		tag = "latest"
	}

	repo, err := remoteRepository(repository, push.Target.User, push.Target.Password)
	if err != nil {
		return "", err
	}

	push.Tag = tag
	index, err := d.pushArtifact(context.Background(), repo, push)
	if err != nil {
		return "", err
	}

	d.logger.Info().
		Str("repository", repository).
		Str("reference", tag).
		Strs("also_tags", push.AlsoTags).
		Str("digest", index.Digest.String()).
		Msg("pushed oci artifact")

	return index.Digest, nil
}

func (d *ociDriver) Published(target Remote, tag string) (PublishedImage, error) {
	repo, err := pushTargetRepository(target)
	if err != nil {
		return PublishedImage{}, err
	}
	return published(context.Background(), repo, tag)
}

func published(ctx context.Context, repo oras.ReadOnlyTarget, tag string) (PublishedImage, error) {
	_, raw, err := oras.FetchBytes(ctx, repo, tag, oras.DefaultFetchBytesOptions)
	if errors.Is(err, errdef.ErrNotFound) {
		return PublishedImage{}, nil
	}
	if err != nil {
		return PublishedImage{}, fmt.Errorf("could not fetch the image tagged %q: %w", tag, err)
	}
	var annotated struct {
		Annotations map[string]string `json:"annotations"`
	}
	if err := json.Unmarshal(raw, &annotated); err != nil {
		return PublishedImage{}, fmt.Errorf("could not decode the image tagged %q: %w", tag, err)
	}
	return PublishedImage{
		ContentDigest: digest.Digest(annotated.Annotations[ContentDigestAnnotation]),
		Version:       annotated.Annotations[ocispec.AnnotationVersion],
	}, nil
}

func (d *ociDriver) TagDigest(target Remote, tag string) (digest.Digest, error) {
	repo, err := pushTargetRepository(target)
	if err != nil {
		return "", err
	}
	desc, err := repo.Resolve(context.Background(), tag)
	switch {
	case errors.Is(err, errdef.ErrNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("could not resolve tag %q: %w", tag, err)
	}
	return desc.Digest, nil
}

func (d *ociDriver) Tags(target Remote) ([]string, error) {
	repo, err := pushTargetRepository(target)
	if err != nil {
		return nil, err
	}
	tags, err := registry.Tags(context.Background(), repo)
	var response *errcode.ErrorResponse
	if errors.As(err, &response) && response.StatusCode == http.StatusNotFound {
		d.logger.Info().Str("repository", target.URL).Msg("repository does not exist yet, it is created by the first push")
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not list the tags of %s: %w", target.URL, err)
	}
	return tags, nil
}

func pushTargetRepository(target Remote) (*remote.Repository, error) {
	repository, err := normalizeOCIRepository(target.URL)
	if err != nil {
		return nil, err
	}
	return remoteRepository(repository, target.User, target.Password)
}

// pushArtifact pushes the layer once and tags the index over it with
// push.Tag and each of push.AlsoTags - a tag only points at what was
// already pushed. The index records push.Tag as its version.
func (d *ociDriver) pushArtifact(ctx context.Context, repo oras.Target, push PushRequest) (*ocispec.Descriptor, error) {
	layer := push.Content
	content, err := layer.open()
	if err != nil {
		return nil, err
	}
	err = pushIfMissing(ctx, repo, layer.descriptor, content)
	content.Close()
	if err != nil {
		return nil, fmt.Errorf("push layer blob failed: %w", err)
	}

	var manifests []ocispec.Descriptor
	for _, arch := range []string{"amd64", "arm64"} {
		manifest, err := d.pushImage(ctx, repo, layer.descriptor, push.Labels, arch)
		if err != nil {
			return nil, fmt.Errorf("failed to create oci image: %w", err)
		}
		manifests = append(manifests, *manifest)
	}

	index, err := d.createIndex(manifests, xtrapkgMediaType, indexAnnotations(push))
	if err != nil {
		return nil, fmt.Errorf("failed to create oci index: %w", err)
	}
	if err := pushIfMissing(ctx, repo, index.Descriptor, bytes.NewReader(index.Blob)); err != nil {
		return nil, fmt.Errorf("push index failed: %w", err)
	}
	d.logger.Debug().Str("indexDigest", index.Descriptor.Digest.String()).Msg("created index digest")

	for _, tag := range append([]string{push.Tag}, push.AlsoTags...) {
		if err := repo.Tag(ctx, index.Descriptor, tag); err != nil {
			return nil, fmt.Errorf("tag index as %q failed: %w", tag, err)
		}
	}
	return &index.Descriptor, nil
}

// pushImage pushes the config and the manifest of the image for arch. The
// manifest stays digest-addressed - only the index that references it gets
// the human-readable tag.
func (d *ociDriver) pushImage(ctx context.Context, repo oras.Target, layer ocispec.Descriptor, labels map[string]string, arch string) (*ocispec.Descriptor, error) {
	contentDigest := layer.Annotations[orasfile.AnnotationDigest]
	d.logger.Debug().Str("contentDigest", contentDigest).Msg("created content digest")

	config, err := d.createConfig(contentDigest, labels, arch)
	if err != nil {
		return nil, fmt.Errorf("failed to create config: %v", err)
	}
	if err := pushIfMissing(ctx, repo, config.Descriptor, bytes.NewReader(config.Blob)); err != nil {
		return nil, fmt.Errorf("push config blob failed: %v", err)
	}
	d.logger.Debug().Str("configDigest", config.Descriptor.Digest.String()).Msg("created config digest")

	manifest, err := d.createManifest(config.Descriptor, layer, xtrapkgMediaType, arch)
	if err != nil {
		return nil, fmt.Errorf("failed to create manifest: %v", err)
	}
	if err := pushIfMissing(ctx, repo, manifest.Descriptor, bytes.NewReader(manifest.Blob)); err != nil {
		return nil, fmt.Errorf("push manifest failed: %v", err)
	}
	d.logger.Debug().Str("manifestDigest", manifest.Descriptor.Digest.String()).Msg("created manifest digest")

	return &manifest.Descriptor, nil
}

// pushIfMissing skips content the repository already holds - both images
// share the one layer, and republishing unchanged content repeats them all.
func pushIfMissing(ctx context.Context, repo oras.Target, desc ocispec.Descriptor, content io.Reader) error {
	exists, err := repo.Exists(ctx, desc)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	return repo.Push(ctx, desc, content)
}

func indexAnnotations(push PushRequest) map[string]string {
	annotations := maps.Clone(push.Labels)
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[ContentDigestAnnotation] = push.Content.ContentDigest.String()
	annotations[ocispec.AnnotationVersion] = push.Tag
	if !push.Created.IsZero() {
		annotations[ocispec.AnnotationCreated] = push.Created.UTC().Format(time.RFC3339)
	}
	return annotations
}

func (d *ociDriver) createIndex(manifestDesc []ocispec.Descriptor, artifactType string, annotations map[string]string) (*imagePart, error) {
	index := ocispec.Index{
		Versioned:    specs.Versioned{SchemaVersion: 2},
		MediaType:    ocispec.MediaTypeImageIndex,
		ArtifactType: artifactType,
		Manifests:    manifestDesc,
		Annotations:  annotations,
	}

	indexBytes, err := json.Marshal(index)
	if err != nil {
		return nil, fmt.Errorf("could not encode oci index: %v", err)
	}
	d.logger.Debug().Str("indexJson", string(indexBytes)).Msg("created index JSON")

	indexDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromBytes(indexBytes),
		Size:      int64(len(indexBytes)),
	}

	return &imagePart{
		Descriptor: indexDesc,
		Blob:       indexBytes,
	}, nil
}

func (d *ociDriver) createManifest(configDesc ocispec.Descriptor, layerDesc ocispec.Descriptor, artifactType string, arch string) (*imagePart, error) {
	manifest := ocispec.Manifest{
		Versioned:    specs.Versioned{SchemaVersion: 2},
		MediaType:    ocispec.MediaTypeImageManifest,
		ArtifactType: artifactType,
		Config:       configDesc,
		Layers:       []ocispec.Descriptor{layerDesc},
	}

	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return nil, fmt.Errorf("could not encode oci manifest: %v", err)
	}
	d.logger.Debug().Str("manifestJson", string(manifestBytes)).Msg("created manifest JSON")

	manifestDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromBytes(manifestBytes),
		Size:      int64(len(manifestBytes)),
		Platform: &ocispec.Platform{
			OS:           "linux",
			Architecture: arch,
		},
	}

	return &imagePart{
		Descriptor: manifestDesc,
		Blob:       manifestBytes,
	}, nil
}

func (d *ociDriver) createConfig(contentDigest string, labels map[string]string, arch string) (*imagePart, error) {
	config := ocispec.Image{
		Config: ocispec.ImageConfig{Labels: labels},
		Platform: ocispec.Platform{
			OS:           "linux",
			Architecture: arch,
		},
		RootFS: ocispec.RootFS{
			Type:    "layers",
			DiffIDs: []digest.Digest{digest.Digest(contentDigest)},
		},
	}

	configJson, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("could not encode oci config: %v", err)
	}
	d.logger.Debug().Str("configJson", string(configJson)).Msg("created config JSON")

	configDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageConfig,
		Digest:    digest.FromBytes(configJson),
		Size:      int64(len(configJson)),
	}

	return &imagePart{
		Descriptor: configDesc,
		Blob:       configJson,
	}, nil
}

func normalizeOCIRepository(raw string) (string, error) {
	input := strings.TrimSpace(raw)
	if input == "" {
		return "", nil
	}

	input = strings.TrimPrefix(input, "oci://")
	input = strings.TrimPrefix(input, "OCI://")

	ref, err := registry.ParseReference(input)
	if err != nil {
		return "", fmt.Errorf("invalid oci repository %q: %w", raw, err)
	}
	if err := ref.ValidateRepository(); err != nil {
		return "", fmt.Errorf("invalid oci repository %q: %w", raw, err)
	}

	return ref.Registry + "/" + ref.Repository, nil
}

func remoteRepository(ref, user, password string) (*remote.Repository, error) {
	repo, err := remote.NewRepository(ref)
	if err != nil {
		return nil, fmt.Errorf("invalid oci repository %q: %w", ref, err)
	}
	registry := repo.Reference.Registry

	httpClient := retry.DefaultClient
	if isLoopbackRegistry(registry) {
		transport := loopbackTransport()
		httpClient = &http.Client{Transport: retry.NewTransport(transport)}
		repo.PlainHTTP = !speaksHTTPS(transport, registry)
	}
	repo.Client = &auth.Client{
		Client:     httpClient,
		Cache:      auth.NewCache(),
		Credential: registryCredential(registry, user, password),
	}

	return repo, nil
}

// registryCredential uses the given user and password, or else whatever the
// docker config ($DOCKER_CONFIG/config.json or ~/.docker/config.json) holds
// for registry. A registry it knows nothing about is accessed anonymously -
// and so is one the docker config cannot answer for, e.g. because the
// credential helper it names is not installed: that must not break pulling
// public images.
func registryCredential(registry, user, password string) auth.CredentialFunc {
	user, password = strings.TrimSpace(user), strings.TrimSpace(password)
	if user != "" || password != "" {
		return auth.StaticCredential(registry, auth.Credential{Username: user, Password: password})
	}

	anonymous := func(context.Context, string) (auth.Credential, error) { return auth.EmptyCredential, nil }
	store, err := credentials.NewStoreFromDocker(credentials.StoreOptions{})
	if err != nil {
		return anonymous
	}
	fromDockerConfig := credentials.Credential(store)
	return func(ctx context.Context, hostport string) (auth.Credential, error) {
		credential, err := fromDockerConfig(ctx, hostport)
		if err != nil {
			return anonymous(ctx, hostport)
		}
		return credential, nil
	}
}

// isLoopbackRegistry reports whether registry runs on this machine.
func isLoopbackRegistry(registry string) bool {
	host := registry
	if h, _, err := net.SplitHostPort(registry); err == nil {
		host = h
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// loopbackTransport is for a registry on this machine, which - as docker
// treats it - may well use a self-signed certificate.
func loopbackTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	return transport
}

// speaksHTTPS reports whether registry answers over HTTPS. Like docker, a
// registry on this machine is tried over HTTPS first and over plain HTTP
// when that fails.
func speaksHTTPS(transport http.RoundTripper, registry string) bool {
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	resp, err := client.Get("https://" + registry + "/v2/")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

// fetchManifest resolves reference to the image manifest to pull. An index
// - what Push publishes, or a multi-platform image - is narrowed to one of
// its images by choose.
func fetchManifest(ctx context.Context, repo oras.ReadOnlyTarget, reference string, choose manifestChooser) (ocispec.Manifest, []byte, error) {
	desc, err := repo.Resolve(ctx, reference)
	if err != nil {
		return ocispec.Manifest{}, nil, err
	}
	raw, err := content.FetchAll(ctx, repo, desc)
	if err != nil {
		return ocispec.Manifest{}, nil, err
	}

	if desc.MediaType == ocispec.MediaTypeImageIndex || desc.MediaType == dockerManifestListMediaType {
		var index ocispec.Index
		if err := json.Unmarshal(raw, &index); err != nil {
			return ocispec.Manifest{}, nil, fmt.Errorf("could not decode oci index: %w", err)
		}
		if len(index.Manifests) == 0 {
			return ocispec.Manifest{}, nil, fmt.Errorf("oci index has no manifests")
		}
		chosen, err := choose(index.Manifests)
		if err != nil {
			return ocispec.Manifest{}, nil, err
		}
		raw, err = content.FetchAll(ctx, repo, chosen)
		if err != nil {
			return ocispec.Manifest{}, nil, err
		}
	}

	var manifest ocispec.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return ocispec.Manifest{}, nil, fmt.Errorf("could not decode oci manifest: %w", err)
	}
	return manifest, raw, nil
}

// layerExtractors unpack a package layer by its media type.
var layerExtractors = map[string]func(archivePath, destination string) error{
	ocispec.MediaTypeImageLayerGzip: extractTarGzip,
	"archive/zip":                   unzipArchive,
}

func parseOCIRepositoryAndReference(raw, tagOverride string) (string, string, error) {
	input := strings.TrimSpace(raw)
	if input == "" {
		return "", "", fmt.Errorf("oci url is empty")
	}

	input = strings.TrimPrefix(input, "oci://")
	input = strings.TrimPrefix(input, "OCI://")
	if strings.HasPrefix(strings.ToLower(input), "http://") || strings.HasPrefix(strings.ToLower(input), "https://") {
		u := strings.TrimPrefix(strings.TrimPrefix(input, "https://"), "http://")
		input = u
	}

	ref, err := registry.ParseReference(input)
	if err != nil {
		return "", "", fmt.Errorf("invalid oci reference %q: %w", raw, err)
	}
	if err := ref.ValidateRepository(); err != nil {
		return "", "", fmt.Errorf("invalid oci repository in %q: %w", raw, err)
	}

	repository := ref.Registry + "/" + ref.Repository
	reference := strings.TrimSpace(tagOverride)
	if reference == "" {
		reference = strings.TrimSpace(ref.Reference)
	}
	if reference == "" {
		reference = "latest"
	}

	return repository, reference, nil
}

func validateArtifactType(artifactType string) error {
	const required = "application/vnd.iide.xtrapkg"
	if strings.TrimSpace(artifactType) != required {
		return fmt.Errorf("artifactType must be %q, got %q", required, artifactType)
	}
	return nil
}

func ociCacheHasLayerDigest(stateFile, digest string) bool {
	raw, err := os.ReadFile(stateFile)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(raw)) == strings.TrimSpace(digest)
}

func hashStringOCI(v string) string {
	s := sha1.Sum([]byte(v))
	return hex.EncodeToString(s[:])
}

func unzipArchive(zipPath, destination string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()

	if err := os.MkdirAll(destination, 0o755); err != nil {
		return err
	}

	for _, f := range r.File {
		if strings.TrimSpace(f.Name) == "" {
			continue
		}

		target := filepath.Join(destination, f.Name)
		rel, err := filepath.Rel(destination, target)
		if err != nil {
			return err
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("zip entry escapes destination: %s", f.Name)
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}

		rc, err := f.Open()
		if err != nil {
			return err
		}
		if err := writeReaderToFile(rc, target); err != nil {
			rc.Close()
			return err
		}
		rc.Close()
	}

	return nil
}
