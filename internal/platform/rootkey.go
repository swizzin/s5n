package platform

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/wait"
)

// box's root is an ECDSA P-384 CA. Browsers are withdrawing trust from CA keys
// on P-256, and the root outlives that date, so a root on another key is
// replaced once rather than left to fail a verification years later. See
// docs/box.md "Certificates".
const RootKeyBits = 384

// RootKeyCluster is the platform Cluster plus the read and delete the root's
// re-key needs.
type RootKeyCluster interface {
	Cluster
	Get(ctx context.Context, group, version, kind, namespace, name string) (map[string]any, bool, error)
	Delete(ctx context.Context, group, version, kind, namespace, name string) error
}

// RootKey is one run's decision about box's root key: whether the plan names a
// replacement, the deletion itself, and the wait for the new key.
type RootKey struct {
	// Open builds the cluster client, called only when something is read or deleted.
	Open func() (RootKeyCluster, error)
	Say  say.Reporter
	// Timeout bounds the wait for the replacement; zero means RootTimeout.
	Timeout time.Duration
}

func (r *RootKey) report() say.Reporter { return say.Or(r.Say, nil) }

// rootKeyState is what box read from the root's Secret: the key's label for
// box's row, its curve size, and whether the Secret is there at all.
type rootKeyState struct {
	present bool
	// label names the key a person would recognise: "P-256", "RSA", "Ed25519".
	// Empty is a key box cannot parse, which cert-manager repairs itself.
	label string
	bits  int
}

// replace reports a root outside box's key: an ECDSA P-384 one is the only key
// a run leaves alone.
func (k rootKeyState) replace() bool { return k.label != "" && k.bits != RootKeyBits }

// readRootKey reads box's root. A Secret without a parseable tls.key is left to
// cert-manager, which generates one when the data is empty
// (pkg/controller/certificates/keymanager/keymanager_controller.go:246-249 at v1.21.3).
func readRootKey(ctx context.Context, cl objectReader) (rootKeyState, error) {
	obj, ok, err := cl.Get(ctx, "", "v1", "Secret", CertManagerNamespace, RootSecretName)
	if err != nil {
		return rootKeyState{}, fmt.Errorf("reading box's root: %w", err)
	}
	if !ok {
		return rootKeyState{}, nil
	}
	data, _, _ := unstructured.NestedStringMap(obj, "data")
	raw, err := base64.StdEncoding.DecodeString(data["tls.key"])
	if err != nil {
		return rootKeyState{present: true}, nil
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return rootKeyState{present: true}, nil
	}
	key, err := parsePrivateKey(block.Bytes)
	if err != nil {
		return rootKeyState{present: true}, nil
	}
	switch k := key.(type) {
	case *ecdsa.PrivateKey:
		return rootKeyState{present: true, label: curveLabel(k.Curve.Params().BitSize), bits: k.Curve.Params().BitSize}, nil
	case *rsa.PrivateKey:
		return rootKeyState{present: true, label: "RSA", bits: -1}, nil
	case ed25519.PrivateKey:
		return rootKeyState{present: true, label: "Ed25519", bits: -1}, nil
	default:
		return rootKeyState{present: true, label: "another algorithm", bits: -1}, nil
	}
}

// parsePrivateKey reads the encodings cert-manager and an operator's openssl may
// write: PKCS#8, SEC 1 and PKCS#1.
func parsePrivateKey(der []byte) (any, error) {
	if key, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		return key, nil
	}
	if key, err := x509.ParseECPrivateKey(der); err == nil {
		return key, nil
	}
	return x509.ParsePKCS1PrivateKey(der)
}

// curveLabel is the curve as a person knows it: P-256, not secp256r1.
func curveLabel(bits int) string { return fmt.Sprintf("P-%d", bits) }

// Plan reports whether this run would replace the root's key, and names the key
// it would replace: the confirm's plan says so before anything is written.
func (r *RootKey) Plan(ctx context.Context) (bool, string, error) {
	cl, err := r.Open()
	if err != nil {
		return false, "", err
	}
	key, err := readRootKey(ctx, cl)
	if err != nil {
		return false, "", err
	}
	if !key.replace() {
		return false, "", nil
	}
	return true, key.label, nil
}

// Replace deletes box's root Secret when its key is not P-384, so cert-manager
// issues a new root and the run re-issues every host and rewrites every anchor.
//
// cert-manager does not re-key one itself: with rotationPolicy Never it refuses
// a key that no longer matches the spec and waits for a person
// (pkg/controller/certificates/keymanager/keymanager_controller.go:236-262 at v1.21.3).
// A missing Secret is generated from the applied spec
// (keymanager_controller.go:236-242), because the trigger chain asks for issuance
// when the Secret is gone (internal/controller/certificates/policies/policies.go:71-74).
//
// The Secret is read again, never trusted from the plan: a plan can outlive the
// cluster, and deleting a P-384 root would orphan every certificate made from it.
func (r *RootKey) Replace(ctx context.Context) (bool, error) {
	cl, err := r.Open()
	if err != nil {
		return false, err
	}
	key, err := readRootKey(ctx, cl)
	if err != nil {
		return false, err
	}
	if !key.replace() {
		return false, nil
	}
	step := r.report().Start(say.Op{Label: "replacing box's root (its key is " + key.label + ")"})
	if err := cl.Delete(ctx, "", "v1", "Secret", CertManagerNamespace, RootSecretName); err != nil {
		step.Failed(err)
		return false, fmt.Errorf("replacing box's root: %w", err)
	}
	step.Done("")
	r.report().Rows([]say.Row{{
		Mark:  say.MarkNote,
		Name:  "root CA",
		State: "replaced",
		Facts: []string{"its key was " + key.label},
		Why:   "a browser or OS that trusted the old root needs the new one",
	}})
	return true, nil
}

// Await waits for the replacement to be issued: the Secret back with an ECDSA
// P-384 key. The Certificate's Ready can still be the old one's for a moment
// after the delete, so the key is the evidence.
func (r *RootKey) Await(ctx context.Context) error {
	cl, err := r.Open()
	if err != nil {
		return err
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = RootTimeout
	}
	waited, err := wait.Until(ctx, timeout, 2*time.Second, func(ctx context.Context) (bool, error) {
		key, err := readRootKey(ctx, cl)
		if err != nil {
			return false, err
		}
		return key.present && key.bits == RootKeyBits, nil
	})
	if err != nil {
		return err
	}
	if !waited.Done {
		return fmt.Errorf("box's root was replaced, but its new key is not ECDSA P-384 after %s: check `kubectl -n %s get certificate %s`", timeout, CertManagerNamespace, RootCertificateName)
	}
	return nil
}

// AnchorKeyOutdated names the key of a root certificate box would replace ("P-256",
// "RSA", ...), or "" for a P-384 one and for bytes that are not a certificate. The
// anchor is the copy of the root a seedbox may read, so `box status` asks it.
func AnchorKeyOutdated(certPEM []byte) string {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != pemCertificate {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return ""
	}
	switch k := cert.PublicKey.(type) {
	case *ecdsa.PublicKey:
		if bits := k.Curve.Params().BitSize; bits != RootKeyBits {
			return curveLabel(bits)
		}
		return ""
	case *rsa.PublicKey:
		return "RSA"
	case ed25519.PublicKey:
		return "Ed25519"
	}
	return "another algorithm"
}
