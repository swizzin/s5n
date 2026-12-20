package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeRegistry is the subset of an OCI distribution registry the mirror uses:
// manifests, blobs and monolithic blob uploads.
type fakeRegistry struct {
	mu        sync.Mutex
	blobs     map[string][]byte // repo + "@" + digest -> bytes
	manifests map[string][]byte // repo + "@" + digest -> bytes
	tags      map[string]string // repo + ":" + tag -> digest
	uploads   map[string]string // upload id -> repo
	next      int
}

func newFakeRegistry() *fakeRegistry {
	return &fakeRegistry{
		blobs:     map[string][]byte{},
		manifests: map[string][]byte{},
		tags:      map[string]string{},
		uploads:   map[string]string{},
	}
}

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (f *fakeRegistry) putManifest(repo, tag string, manifest []byte) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	digest := digestOf(manifest)
	f.manifests[repo+"@"+digest] = append([]byte(nil), manifest...)
	if tag != "" {
		f.tags[repo+":"+tag] = digest
	}
	return digest
}

func (f *fakeRegistry) putBlob(repo, digest string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blobs[repo+"@"+digest] = append([]byte(nil), data...)
}

func (f *fakeRegistry) tagDigest(repo, tag string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tags[repo+":"+tag]
}

func (f *fakeRegistry) manifest(repo, digest string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]byte(nil), f.manifests[repo+"@"+digest]...)
}

func (f *fakeRegistry) blob(repo, digest string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]byte(nil), f.blobs[repo+"@"+digest]...)
}

func (f *fakeRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v2/" {
		w.WriteHeader(http.StatusOK)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/v2/")
	repo, rest, ok := strings.Cut(path, "/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case strings.HasPrefix(rest, "blobs/uploads"):
		f.serveBlobUpload(w, r, repo, rest)
	case strings.HasPrefix(rest, "blobs/"):
		f.serveBlob(w, r, repo, rest)
	case strings.HasPrefix(rest, "manifests/"):
		f.serveManifest(w, r, repo, rest)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeRegistry) serveBlobUpload(w http.ResponseWriter, r *http.Request, repo, rest string) {
	id := strings.TrimPrefix(rest, "blobs/uploads/")
	switch r.Method {
	case http.MethodPost:
		f.next++
		upload := strconv.Itoa(f.next)
		f.uploads[upload] = repo
		w.Header().Set("Location", "/v2/"+repo+"/blobs/uploads/"+upload)
		w.Header().Set("Docker-Upload-UUID", upload)
		w.WriteHeader(http.StatusAccepted)
	case http.MethodPut:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		digest := r.URL.Query().Get("digest")
		if digestOf(body) != digest || f.uploads[id] != repo {
			http.Error(w, "digest mismatch", http.StatusBadRequest)
			return
		}
		f.blobs[repo+"@"+digest] = body
		w.Header().Set("Docker-Content-Digest", digest)
		w.WriteHeader(http.StatusCreated)
	default:
		http.Error(w, "method", http.StatusMethodNotAllowed)
	}
}

func (f *fakeRegistry) serveBlob(w http.ResponseWriter, r *http.Request, repo, rest string) {
	digest := strings.TrimPrefix(rest, "blobs/")
	data, ok := f.blobs[repo+"@"+digest]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (f *fakeRegistry) serveManifest(w http.ResponseWriter, r *http.Request, repo, rest string) {
	ref := strings.TrimPrefix(rest, "manifests/")
	if r.Method == http.MethodPut {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		digest := digestOf(body)
		f.manifests[repo+"@"+digest] = body
		if !strings.HasPrefix(ref, "sha256:") {
			f.tags[repo+":"+ref] = digest
		}
		w.Header().Set("Docker-Content-Digest", digest)
		w.WriteHeader(http.StatusCreated)
		return
	}
	digest := ref
	if !strings.HasPrefix(ref, "sha256:") {
		var found bool
		digest, found = f.tags[repo+":"+ref]
		if !found {
			http.NotFound(w, r)
			return
		}
	}
	data, ok := f.manifests[repo+"@"+digest]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func TestMirrorPreservesChartManifestDigest(t *testing.T) {
	reg := newFakeRegistry()
	config := []byte(`{"name":"s5n","version":"0.8.32"}`)
	layer := []byte("chart archive bytes")
	configDigest, layerDigest := digestOf(config), digestOf(layer)
	manifest := []byte(fmt.Sprintf(
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.cncf.helm.config.v1+json","digest":%q,"size":%d},"layers":[{"mediaType":"application/vnd.cncf.helm.chart.content.v1.tar+gzip","digest":%q,"size":%d}]}`,
		configDigest, len(config), layerDigest, len(layer)))
	digest := reg.putManifest("src", "0.8.32", manifest)
	reg.putBlob("src", configDigest, config)
	reg.putBlob("src", layerDigest, layer)

	srv := httptest.NewServer(reg)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	var out bytes.Buffer
	if err := run(context.Background(), []string{
		"oci://" + host + "/src",
		"oci://" + host + "/dst",
		"0.8.32",
	}, &out); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := reg.tagDigest("dst", "0.8.32"); got != digest {
		t.Fatalf("destination tag digest = %s, want preserved source digest %s", got, digest)
	}
	if got := reg.manifest("dst", digest); !bytes.Equal(got, manifest) {
		t.Fatalf("destination manifest was rewritten:\n got %s\nwant %s", got, manifest)
	}
	if got := reg.blob("dst", configDigest); !bytes.Equal(got, config) {
		t.Fatalf("destination config blob = %q, want %q", got, config)
	}
	if got := reg.blob("dst", layerDigest); !bytes.Equal(got, layer) {
		t.Fatalf("destination chart blob = %q, want %q", got, layer)
	}
	if got, want := out.String(), "0.8.32 "+digest+"\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestMirrorReportsMissingSourceTag(t *testing.T) {
	reg := newFakeRegistry()
	srv := httptest.NewServer(reg)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	err := run(context.Background(), []string{
		"oci://" + host + "/src",
		"oci://" + host + "/dst",
		"9.9.9",
	}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "9.9.9: resolve source") {
		t.Fatalf("run(missing tag) = %v, want source resolve error naming the tag", err)
	}
}

func TestMirrorUsage(t *testing.T) {
	if err := run(context.Background(), []string{"src", "dst"}, io.Discard); err == nil {
		t.Fatal("run with no tag succeeded")
	}
}
