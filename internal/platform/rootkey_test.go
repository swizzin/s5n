package platform

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/swizzin/s5n/internal/say"
)

// rootKeyPair is one root: a self-signed CA and its private key, the two fields
// cert-manager writes into the Secret.
func rootKeyPair(t *testing.T, key crypto.Signer) (certPEM, keyPEM []byte) {
	t.Helper()
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "s5n box root"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

func ecdsaKey(t *testing.T, curve elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// rootSecretDoc is the root's Secret: the two fields, base64 as the API has them.
func rootSecretDoc(certPEM, keyPEM []byte) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": RootSecretName, "namespace": CertManagerNamespace},
		"data": map[string]any{
			"tls.crt": base64.StdEncoding.EncodeToString(certPEM),
			"tls.key": base64.StdEncoding.EncodeToString(keyPEM),
		},
	}
}

func newRootKey(cl RootKeyCluster) *RootKey {
	return &RootKey{Open: func() (RootKeyCluster, error) { return cl, nil }, Timeout: 20 * time.Millisecond}
}

// The decision is the key box would sign with: P-384 is left alone, another
// ECDSA curve is replaced, and something box cannot read is cert-manager's own
// to repair rather than box's to delete.
func TestRootKeyPlanReadsTheSecretsKey(t *testing.T) {
	makeSecret := func(key crypto.Signer) map[string]any {
		certPEM, keyPEM := rootKeyPair(t, key)
		return rootSecretDoc(certPEM, keyPEM)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		secret  map[string]any
		replace bool
		label   string
	}{
		{"P-384 is box's own key", makeSecret(ecdsaKey(t, elliptic.P384())), false, ""},
		{"P-256 is replaced", makeSecret(ecdsaKey(t, elliptic.P256())), true, "P-256"},
		{"P-521 is replaced", makeSecret(ecdsaKey(t, elliptic.P521())), true, "P-521"},
		{"RSA is replaced", makeSecret(rsaKey), true, "RSA"},
		{"Ed25519 is replaced", makeSecret(edKey), true, "Ed25519"},
		{"no Secret yet", nil, false, ""},
		{"an unreadable key is left to cert-manager", map[string]any{
			"data": map[string]any{"tls.key": base64.StdEncoding.EncodeToString([]byte("not a key"))},
		}, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cl := newFakeHostCA()
			if tc.secret != nil {
				cl.put("Secret", CertManagerNamespace, RootSecretName, tc.secret)
			}
			replace, label, err := newRootKey(cl).Plan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if replace != tc.replace || label != tc.label {
				t.Fatalf("Plan = %v, %q; want %v, %q", replace, label, tc.replace, tc.label)
			}
		})
	}
}

// Replace removes the Secret and says why: the next issuance makes a P-384 key.
// A missing Secret and a P-384 one are left for cert-manager to leave alone.
func TestRootKeyReplaceDeletesOnlyAnotherKey(t *testing.T) {
	p256Cert, p256Key := rootKeyPair(t, ecdsaKey(t, elliptic.P256()))
	cl := newFakeHostCA()
	cl.put("Secret", CertManagerNamespace, RootSecretName, rootSecretDoc(p256Cert, p256Key))
	var out bytes.Buffer
	r := newRootKey(cl)
	r.Say = &say.Plain{W: &out, Log: &out}

	replaced, err := r.Replace(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !replaced {
		t.Fatal("a P-256 root was not replaced")
	}
	if len(cl.deleted) != 1 || cl.deleted[0] != objectKey("Secret", CertManagerNamespace, RootSecretName) {
		t.Fatalf("deleted %v, want box's root Secret", cl.deleted)
	}
	for _, want := range []string{"its key was P-256", "trusted the old root"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("the row is missing %q:\n%s", want, out.String())
		}
	}

	// The Secret is gone: a second run has nothing to delete.
	replaced, err = r.Replace(context.Background())
	if err != nil || replaced {
		t.Fatalf("Replace on a missing Secret = %v, %v; want false, nil", replaced, err)
	}
	if len(cl.deleted) != 1 {
		t.Fatalf("a missing Secret was deleted again: %v", cl.deleted)
	}

	// P-384 is box's own key: nothing to do.
	p384Cert, p384Key := rootKeyPair(t, ecdsaKey(t, elliptic.P384()))
	cl2 := newFakeHostCA()
	cl2.put("Secret", CertManagerNamespace, RootSecretName, rootSecretDoc(p384Cert, p384Key))
	replaced, err = newRootKey(cl2).Replace(context.Background())
	if err != nil || replaced {
		t.Fatalf("Replace on a P-384 root = %v, %v; want false, nil", replaced, err)
	}
	if len(cl2.deleted) != 0 {
		t.Fatalf("a P-384 root was deleted: %v", cl2.deleted)
	}
}

// After the delete the wait is for the new key, not the old Certificate's stale
// Ready: the Secret is gone for a moment and its status can still say Ready.
func TestRootKeyAwaitWaitsForTheNewKey(t *testing.T) {
	p256Cert, p256Key := rootKeyPair(t, ecdsaKey(t, elliptic.P256()))
	cl := newFakeHostCA()
	cl.put("Secret", CertManagerNamespace, RootSecretName, rootSecretDoc(p256Cert, p256Key))
	r := newRootKey(cl)
	if err := r.Await(context.Background()); err == nil {
		t.Fatal("the wait passed while the root was still P-256")
	}

	p384Cert, p384Key := rootKeyPair(t, ecdsaKey(t, elliptic.P384()))
	cl.put("Secret", CertManagerNamespace, RootSecretName, rootSecretDoc(p384Cert, p384Key))
	if err := r.Await(context.Background()); err != nil {
		t.Fatalf("the wait did not see the P-384 root: %v", err)
	}
}

// rekeyCluster is the platform's fake plus a hook cert-manager would answer a
// deleted root with: a new key from the spec just applied.
type rekeyCluster struct {
	*fakeCertCluster
	events []string
	after  func()
}

func (c *rekeyCluster) Apply(ctx context.Context, docs []map[string]any) error {
	c.events = append(c.events, "apply")
	return c.fakeCertCluster.Apply(ctx, docs)
}

func (c *rekeyCluster) Delete(ctx context.Context, group, version, kind, namespace, name string) error {
	c.events = append(c.events, "delete")
	if err := c.fakeCertCluster.Delete(ctx, group, version, kind, namespace, name); err != nil {
		return err
	}
	if c.after != nil {
		c.after()
	}
	return nil
}

// One run from a P-256 root: the manifests go in first (the new spec is what
// cert-manager generates from), then the Secret is deleted, then the CA issuer
// is applied over the P-384 root. The host's certificate and the anchor are
// both re-pointed at that root by the steps that follow it.
func TestRekeyRunLeavesHostsAndAnchorOnTheNewRoot(t *testing.T) {
	const host = "box.example.test"
	name := CertificateName(host)
	oldCert, oldKey := rootKeyPair(t, ecdsaKey(t, elliptic.P256()))
	newCert, newKey := rootKeyPair(t, ecdsaKey(t, elliptic.P384()))

	cl := &rekeyCluster{fakeCertCluster: &fakeCertCluster{ready: true, serves: true}}
	cl.put("Secret", CertManagerNamespace, RootSecretName, rootSecretDoc(oldCert, oldKey))
	cl.put("Secret", GatewayNamespace, name, secretDoc(t, name, GatewayNamespace, "ca.crt", oldCert, "tls.crt", []byte("old-leaf")))
	cl.put("Certificate", GatewayNamespace, name, map[string]any{
		"metadata": map[string]any{"name": name, "namespace": GatewayNamespace, "generation": int64(3)},
	})
	// cert-manager's answer to the deletion: a root on the spec's curve.
	cl.after = func() {
		cl.put("Secret", CertManagerNamespace, RootSecretName, rootSecretDoc(newCert, newKey))
	}
	// And its answer to followRoot's Issuing condition: a leaf from that root.
	cl.onStatus = func(f *fakeCertCluster) {
		f.put("Secret", GatewayNamespace, name, secretDoc(t, name, GatewayNamespace, "ca.crt", newCert, "tls.crt", []byte("new-leaf")))
	}

	var out bytes.Buffer
	reporter := &say.Plain{W: &out, Log: &out}
	d := &Decision{
		Say:         reporter,
		Open:        func() (Cluster, error) { return cl, nil },
		Root:        newRootKey(cl),
		RootTimeout: time.Second,
		Poll:        time.Millisecond,
	}
	d.Root.Say = reporter
	docs, err := issuerObjects("")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.applyIssuers(context.Background(), cl, Step{Kind: StepIssuers, Documents: docs, Rekey: true}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cl.events, ","); got != "apply,delete,apply" {
		t.Fatalf("the run's order = %s, want the manifests, the delete, the CA issuer", got)
	}
	if len(cl.writes) != 2 {
		t.Fatalf("applied %d waves, want two", len(cl.writes))
	}
	if kind, _, caName := objectMeta(cl.writes[1][0]); kind != "ClusterIssuer" || caName != SelfSignedIssuer {
		t.Fatalf("the second wave is %s %s, want the CA issuer", kind, caName)
	}

	// The same run's per-host step: a leaf signed by the old root is re-issued.
	certs := &CertificateDecision{
		Host:    host,
		Issuer:  SelfSignedIssuer,
		Open:    func() (CertificateCluster, error) { return cl, nil },
		Timeout: time.Second,
	}
	if _, err := certs.followRoot(context.Background(), cl, name); err != nil {
		t.Fatal(err)
	}
	hostSecret, _, _ := cl.Get(context.Background(), "", "v1", "Secret", GatewayNamespace, name)
	data, _, _ := unstructured.NestedStringMap(hostSecret, "data")
	caCert, _ := base64.StdEncoding.DecodeString(data["ca.crt"])
	if string(caCert) != string(newCert) {
		t.Fatal("the host's certificate does not chain to the new root")
	}

	// And the anchor follows the certificate the box now serves.
	anchor := &HostCADecision{
		Namespace: "seedbox",
		Issuer:    SelfSignedIssuer,
		Open:      func() (HostCACluster, error) { return cl, nil },
		Say:       reporter,
	}
	if _, err := anchor.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(cl.writes) != 3 {
		t.Fatalf("applied %d waves, want the two issuer waves and the anchor", len(cl.writes))
	}
	cm := cl.writes[2][0]
	if kind, namespace, name := objectMeta(cm); kind != "ConfigMap" || namespace != "seedbox" || name != HostCAName {
		t.Fatalf("the last write is %s %s/%s, want the host CA ConfigMap", kind, namespace, name)
	}
	anchorData, _, _ := unstructured.NestedStringMap(cm, "data")
	if anchorData[HostCAKey] != string(newCert) {
		t.Fatal("the anchor does not hold the new root")
	}
}

// A plan shown before the confirm names the replacement, so a person knows the
// run changes the root and the trust that goes with it.
func TestPlanNamesTheRootReplacement(t *testing.T) {
	p256Cert, p256Key := rootKeyPair(t, ecdsaKey(t, elliptic.P256()))
	f := newFixture()
	cl := newFakeHostCA()
	cl.put("Secret", CertManagerNamespace, RootSecretName, rootSecretDoc(p256Cert, p256Key))
	f.d.Root = newRootKey(cl)
	f.d.Root.Say = f.d.Say

	plan, err := f.d.PlanFor(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	want := "box's root: P-384, replacing its P-256 key"
	if len(plan.Notes) != 1 || plan.Notes[0] != want {
		t.Fatalf("plan notes = %v, want %q", plan.Notes, want)
	}
	marked := false
	for _, s := range plan.Steps {
		if s.Kind == StepIssuers && s.Rekey {
			marked = true
		}
	}
	if !marked {
		t.Fatal("the issuer step is not marked for the re-key")
	}
	if text := plainPlan(t, plan); !strings.Contains(text, "· "+want) {
		t.Fatalf("the plan does not print the replacement:\n%s", text)
	}

	// The same box after the re-key: no note, and no marked step.
	p384Cert, p384Key := rootKeyPair(t, ecdsaKey(t, elliptic.P384()))
	cl.put("Secret", CertManagerNamespace, RootSecretName, rootSecretDoc(p384Cert, p384Key))
	plan, err = f.d.PlanFor(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Notes) != 0 {
		t.Fatalf("a P-384 box plans a replacement: %v", plan.Notes)
	}
}

// A run that deletes a Secret asks for that permission before the confirm, like
// every other write; a run that does not never asks.
func TestPreflightAsksForTheRootSecretsDeletion(t *testing.T) {
	plan, err := BuildPlan(pins, allInstall, "eg", "")
	if err != nil {
		t.Fatal(err)
	}
	hasDelete := func(access []Access) bool {
		for _, a := range access {
			if a.Verb == "delete" && a.Resource == "secrets" && a.Namespace == CertManagerNamespace {
				return true
			}
		}
		return false
	}
	if hasDelete(preflightAccess(plan)) {
		t.Fatal("a run that replaces no root asks to delete a Secret")
	}
	for i := range plan.Steps {
		if plan.Steps[i].Kind == StepIssuers {
			plan.Steps[i].Rekey = true
		}
	}
	if !hasDelete(preflightAccess(plan)) {
		t.Fatal("a run that replaces the root does not ask to delete its Secret")
	}
}

func TestAnchorKeyOutdated(t *testing.T) {
	p256, _ := testCA(t, "old root")
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	p384 := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	for _, c := range []struct {
		name string
		pem  []byte
		want string
	}{
		{"a P-256 root is replaced", p256, "P-256"},
		{"a P-384 root is box's", p384, ""},
		{"no certificate says nothing", []byte("not a certificate"), ""},
	} {
		if got := AnchorKeyOutdated(c.pem); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
