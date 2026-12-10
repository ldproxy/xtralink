// Package registrytest runs an in-memory OCI registry over HTTP for tests -
// just enough of the distribution API for oras to push and pull through
// its remote client, without docker or a network.
package registrytest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/opencontainers/go-digest"
)

type manifest struct {
	mediaType string
	body      []byte
}

type registry struct {
	mu        sync.Mutex
	blobs     map[digest.Digest][]byte
	manifests map[digest.Digest]manifest
	tags      map[string]digest.Digest // "<repository>:<tag>"

	tagAfterListing map[string]digest.Digest
	retagAfterPut   map[string]digest.Digest

	blobUploads      int
	blobDownloads    int
	manifestUploads  int
	manifestRequests int
}

// Registry is a running in-memory registry whose traffic a test can count
// and whose content it can fill directly. Host is its "host:port".
type Registry struct {
	Host string
	*registry
}

// Start serves an empty registry over plain HTTP on a loopback address and
// returns its "host:port".
func Start(t *testing.T) string {
	t.Helper()
	return New(t).Host
}

// StartTLS is Start over HTTPS, with a self-signed certificate.
func StartTLS(t *testing.T) string {
	t.Helper()
	server := httptest.NewTLSServer(newRegistry())
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "https://")
}

// New is Start for tests that look at the registry itself.
func New(t *testing.T) *Registry {
	t.Helper()
	registry := newRegistry()
	server := httptest.NewServer(registry)
	t.Cleanup(server.Close)
	return &Registry{Host: strings.TrimPrefix(server.URL, "http://"), registry: registry}
}

func newRegistry() *registry {
	return &registry{
		blobs:     map[digest.Digest][]byte{},
		manifests: map[digest.Digest]manifest{},
		tags:      map[string]digest.Digest{},

		tagAfterListing: map[string]digest.Digest{},
		retagAfterPut:   map[string]digest.Digest{},
	}
}

// BlobUploads counts the blobs pushed over HTTP.
func (r *Registry) BlobUploads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.blobUploads
}

// BlobDownloads counts the blobs fetched over HTTP.
func (r *Registry) BlobDownloads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.blobDownloads
}

// ManifestUploads counts the manifests and indexes put over HTTP - the
// puts that only tag one included.
func (r *Registry) ManifestUploads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.manifestUploads
}

// ManifestRequests counts the manifests and indexes resolved or fetched
// over HTTP.
func (r *Registry) ManifestRequests() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.manifestRequests
}

func (r *Registry) Tag(repository, tag string, d digest.Digest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tags[repository+":"+tag] = d
}

// TagAfterListing points repository:tag at d right after the next tag
// list of repository is served, as a parallel run would that tags just
// after another one listed the tags.
func (r *Registry) TagAfterListing(repository, tag string, d digest.Digest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tagAfterListing[repository+":"+tag] = d
}

// RetagAfterPut points repository:tag at d right after the tag is next
// put, as a parallel run would that tags just after another one.
func (r *Registry) RetagAfterPut(repository, tag string, d digest.Digest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retagAfterPut[repository+":"+tag] = d
}

// Resolve returns the digest repository:tag points at.
func (r *Registry) Resolve(repository, tag string) (digest.Digest, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.tags[repository+":"+tag]
	return d, ok
}

func (r *registry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	path := strings.TrimPrefix(req.URL.Path, "/v2/")
	if path == "" || path == "/" {
		w.WriteHeader(http.StatusOK)
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	switch {
	case strings.Contains(path, "/blobs/uploads/"):
		r.upload(w, req, path)
	case strings.Contains(path, "/blobs/"):
		_, ref, _ := strings.Cut(path, "/blobs/")
		r.blob(w, req, digest.Digest(ref))
	case strings.HasSuffix(path, "/tags/list"):
		r.listTags(w, strings.TrimSuffix(path, "/tags/list"))
	case strings.Contains(path, "/manifests/"):
		repository, ref, _ := strings.Cut(path, "/manifests/")
		r.manifest(w, req, repository, ref)
	default:
		http.NotFound(w, req)
	}
}

func (r *registry) upload(w http.ResponseWriter, req *http.Request, path string) {
	repository, _, _ := strings.Cut(path, "/blobs/uploads/")
	switch req.Method {
	case http.MethodPost:
		w.Header().Set("Location", fmt.Sprintf("/v2/%s/blobs/uploads/%s", repository, uuid.NewString()))
		w.WriteHeader(http.StatusAccepted)
	case http.MethodPut:
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		expected := digest.Digest(req.URL.Query().Get("digest"))
		if digest.FromBytes(body) != expected {
			http.Error(w, "digest mismatch", http.StatusBadRequest)
			return
		}
		r.blobs[expected] = body
		r.blobUploads++
		w.Header().Set("Location", fmt.Sprintf("/v2/%s/blobs/%s", repository, expected))
		w.WriteHeader(http.StatusCreated)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (r *registry) blob(w http.ResponseWriter, req *http.Request, d digest.Digest) {
	body, ok := r.blobs[d]
	if !ok {
		http.NotFound(w, req)
		return
	}
	if req.Method == http.MethodGet {
		r.blobDownloads++
	}
	writeContent(w, req, "application/octet-stream", d, body)
}

func (r *registry) manifest(w http.ResponseWriter, req *http.Request, repository, ref string) {
	switch req.Method {
	case http.MethodPut:
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.manifestUploads++
		d := r.storeManifest(repository, ref, req.Header.Get("Content-Type"), body)
		if retag, ok := r.retagAfterPut[repository+":"+ref]; ok {
			r.tags[repository+":"+ref] = retag
			delete(r.retagAfterPut, repository+":"+ref)
		}
		w.Header().Set("Docker-Content-Digest", d.String())
		w.WriteHeader(http.StatusCreated)
	case http.MethodGet, http.MethodHead:
		r.manifestRequests++
		d, err := digest.Parse(ref)
		if err != nil {
			d = r.tags[repository+":"+ref]
		}
		m, ok := r.manifests[d]
		if !ok {
			http.NotFound(w, req)
			return
		}
		writeContent(w, req, m.mediaType, d, m.body)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// listTags answers in one page, which the distribution API allows when a
// client asks for no page size.
func (r *registry) listTags(w http.ResponseWriter, repository string) {
	tags := []string{}
	for key := range r.tags {
		if tagRepository, tag, _ := strings.Cut(key, ":"); tagRepository == repository {
			tags = append(tags, tag)
		}
	}
	sort.Strings(tags)
	if len(tags) == 0 {
		// As distribution does: a repository exists only once something is tagged in it.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"code": "NAME_UNKNOWN", "message": "repository name not known to registry"}}})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"name": repository, "tags": tags})

	for key, d := range r.tagAfterListing {
		if strings.HasPrefix(key, repository+":") {
			r.tags[key] = d
			delete(r.tagAfterListing, key)
		}
	}
}

// storeManifest keeps body under its digest and, when ref is a tag rather
// than a digest, tags it in repository.
func (r *registry) storeManifest(repository, ref, mediaType string, body []byte) digest.Digest {
	d := digest.FromBytes(body)
	r.manifests[d] = manifest{mediaType: mediaType, body: body}
	if _, err := digest.Parse(ref); err != nil && ref != "" {
		r.tags[repository+":"+ref] = d
	}
	return d
}

func writeContent(w http.ResponseWriter, req *http.Request, mediaType string, d digest.Digest, body []byte) {
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Docker-Content-Digest", d.String())
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(http.StatusOK)
	if req.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}
