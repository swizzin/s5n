// Command ocimirror copies published chart artifacts from one OCI registry to
// another without rewriting their manifests.
//
// The manifest bytes, and so the manifest digest, are copied exactly: a chart
// signature published on the release page covers that digest, and Helm push
// stamps the manifest anew. The e2e mirrors published charts so a published box
// can still verify the original GitHub chart.sig over the preserved digest.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"oras.land/oras-go/v2"
	orasregistry "oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote"
	orasauth "oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/errcode"

	"github.com/swizzin/s5n/internal/fetch"
)

// copyTimeout bounds one tag's copy, including a slow registry.
const copyTimeout = 2 * time.Minute

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout, fetch.Policy{}); err != nil {
		fmt.Fprintln(os.Stderr, "ocimirror:", err)
		os.Exit(1)
	}
}

// run copies each tag from the source repository to the destination repository,
// preserving the manifest digest, and prints one "<tag> <digest>" line per tag.
func run(ctx context.Context, args []string, out io.Writer, retry fetch.Policy) error {
	if len(args) < 3 {
		return errors.New("usage: ocimirror <source-repo> <dest-repo> <tag> [more tags]")
	}
	src, err := newRepository(args[0])
	if err != nil {
		return fmt.Errorf("source repository: %w", err)
	}
	dst, err := newRepository(args[1])
	if err != nil {
		return fmt.Errorf("destination repository: %w", err)
	}
	for _, tag := range args[2:] {
		if strings.TrimSpace(tag) == "" {
			return errors.New("tag must not be empty")
		}
		digest, err := mirrorTag(ctx, src, dst, tag, retry)
		if err != nil {
			return fmt.Errorf("%s: %w", tag, err)
		}
		if _, err := fmt.Fprintf(out, "%s %s\n", tag, digest); err != nil {
			return err
		}
	}
	return nil
}

func newRepository(raw string) (*remote.Repository, error) {
	name := strings.TrimPrefix(strings.TrimSpace(raw), "oci://")
	if name == "" {
		return nil, errors.New("repository is empty")
	}
	repo, err := remote.NewRepository(name)
	if err != nil {
		return nil, err
	}
	repo.PlainHTTP = plainHTTP(name)
	repo.Client = &orasauth.Client{Client: &http.Client{Timeout: copyTimeout}}
	return repo, nil
}

func mirrorTag(ctx context.Context, src, dst *remote.Repository, tag string, retry fetch.Policy) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, copyTimeout)
	defer cancel()
	var digest string
	err := retry.Do(ctx, src.Reference.Repository+":"+tag, func() fetch.Attempt {
		var err error
		digest, err = copyTag(ctx, src, dst, tag)
		return fetch.Attempt{Err: err, Retry: transient(err)}
	})
	return digest, err
}

func transient(err error) bool {
	var answer *errcode.ErrorResponse
	if errors.As(err, &answer) {
		return fetch.Retryable(answer.StatusCode)
	}
	return fetch.IsTransient(err)
}

// copyTag copies one tag's manifest and its blobs and verifies the destination
// resolves the tag to the source manifest digest.
func copyTag(ctx context.Context, src, dst *remote.Repository, tag string) (string, error) {
	srcDesc, err := src.Resolve(ctx, tag)
	if err != nil {
		return "", fmt.Errorf("resolve source: %w", err)
	}
	if _, err := oras.Copy(ctx, src, tag, dst, tag, oras.DefaultCopyOptions); err != nil {
		return "", fmt.Errorf("copy: %w", err)
	}
	dstDesc, err := dst.Resolve(ctx, tag)
	if err != nil {
		return "", fmt.Errorf("resolve destination: %w", err)
	}
	if dstDesc.Digest != srcDesc.Digest {
		return "", fmt.Errorf("destination digest %s differs from source %s", dstDesc.Digest, srcDesc.Digest)
	}
	return dstDesc.Digest.String(), nil
}

// plainHTTP allows plain HTTP only for a loopback registry, matching the chart
// pull's rule: the e2e's registry is one, and nothing else may be in the clear.
func plainHTTP(repository string) bool {
	host := repository
	if ref, err := orasregistry.ParseReference(repository); err == nil {
		host = ref.Registry
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}
