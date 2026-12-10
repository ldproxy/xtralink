package registrytest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// Layer is the content of one layer of an image put into the registry.
type Layer struct {
	MediaType   string
	Annotations map[string]string
	Content     []byte
}

// AddImage stores an image manifest over layers, with an empty config, and
// tags it in repository unless tag is empty. Fixtures added this way are
// not counted as uploads.
func (r *Registry) AddImage(t *testing.T, repository, tag string, platform *ocispec.Platform, layers ...Layer) ocispec.Descriptor {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()

	config := []byte("{}")
	manifest := ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    r.storeBlob(ocispec.MediaTypeImageConfig, config),
	}
	for _, layer := range layers {
		desc := r.storeBlob(layer.MediaType, layer.Content)
		desc.Annotations = layer.Annotations
		manifest.Layers = append(manifest.Layers, desc)
	}
	return r.storeJSON(t, repository, tag, ocispec.MediaTypeImageManifest, manifest, platform)
}

// AddIndex stores an index over manifests and tags it in repository.
// annotations become the index's own.
func (r *Registry) AddIndex(t *testing.T, repository, tag string, annotations map[string]string, manifests ...ocispec.Descriptor) ocispec.Descriptor {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()

	index := ocispec.Index{
		Versioned:   specs.Versioned{SchemaVersion: 2},
		MediaType:   ocispec.MediaTypeImageIndex,
		Manifests:   manifests,
		Annotations: annotations,
	}
	return r.storeJSON(t, repository, tag, ocispec.MediaTypeImageIndex, index, nil)
}

func (r *registry) storeBlob(mediaType string, content []byte) ocispec.Descriptor {
	d := digest.FromBytes(content)
	r.blobs[d] = content
	return ocispec.Descriptor{MediaType: mediaType, Digest: d, Size: int64(len(content))}
}

func (r *registry) storeJSON(t *testing.T, repository, tag, mediaType string, v any, platform *ocispec.Platform) ocispec.Descriptor {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode %s: %v", mediaType, err)
	}
	d := r.storeManifest(repository, tag, mediaType, body)
	return ocispec.Descriptor{MediaType: mediaType, Digest: d, Size: int64(len(body)), Platform: platform}
}

// TarEntry is one entry of a tar built by Tar: a regular file with Content,
// a directory when Dir is set, a symlink to Link, or a hard link to
// HardLink.
type TarEntry struct {
	Name     string
	Content  string
	Dir      bool
	Link     string
	HardLink string
	Mode     int64
}

// File is a regular file entry.
func File(name, content string) TarEntry { return TarEntry{Name: name, Content: content} }

// Tar packs entries, in order, into an uncompressed tar.
func Tar(t *testing.T, entries ...TarEntry) []byte {
	t.Helper()
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	for _, e := range entries {
		header := &tar.Header{Name: e.Name, Mode: e.Mode}
		switch {
		case e.Dir:
			header.Typeflag = tar.TypeDir
		case e.Link != "":
			header.Typeflag, header.Linkname = tar.TypeSymlink, e.Link
		case e.HardLink != "":
			header.Typeflag, header.Linkname = tar.TypeLink, e.HardLink
		default:
			header.Typeflag, header.Size = tar.TypeReg, int64(len(e.Content))
		}
		if header.Mode == 0 {
			header.Mode = 0o644
			if e.Dir {
				header.Mode = 0o755
			}
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatalf("tar header %s: %v", e.Name, err)
		}
		if _, err := tw.Write([]byte(e.Content)); err != nil {
			t.Fatalf("tar content %s: %v", e.Name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	return out.Bytes()
}

// TarGz is Tar, gzipped.
func TarGz(t *testing.T, entries ...TarEntry) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	if _, err := gz.Write(Tar(t, entries...)); err != nil {
		t.Fatalf("gzip: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return out.Bytes()
}
