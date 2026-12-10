// Package registrytest runs an in-memory OCI registry over HTTP for tests -
// just enough of the distribution API for oras to push and pull through
// its remote client, without docker or a network.
package registrytest

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
}

// Start serves an empty registry over plain HTTP on a loopback address and
// returns its "host:port".
func Start(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(newRegistry())
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

// StartTLS is Start over HTTPS, with a self-signed certificate.
func StartTLS(t *testing.T) string {
	t.Helper()
	server := httptest.NewTLSServer(newRegistry())
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "https://")
}

func newRegistry() *registry {
	return &registry{
		blobs:     map[digest.Digest][]byte{},
		manifests: map[digest.Digest]manifest{},
		tags:      map[string]digest.Digest{},
	}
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
		d := digest.FromBytes(body)
		r.manifests[d] = manifest{mediaType: req.Header.Get("Content-Type"), body: body}
		if _, err := digest.Parse(ref); err != nil {
			r.tags[repository+":"+ref] = d
		}
		w.Header().Set("Docker-Content-Digest", d.String())
		w.WriteHeader(http.StatusCreated)
	case http.MethodGet, http.MethodHead:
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

func writeContent(w http.ResponseWriter, req *http.Request, mediaType string, d digest.Digest, body []byte) {
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Docker-Content-Digest", d.String())
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(http.StatusOK)
	if req.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}
