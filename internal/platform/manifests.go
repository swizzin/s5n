package platform

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	admissionassets "github.com/swizzin/s5n/install/platform/admission"
	certmanagerassets "github.com/swizzin/s5n/install/platform/cert-manager"
	gatewayassets "github.com/swizzin/s5n/install/platform/gateway"
	"github.com/swizzin/s5n/internal/kube"
)

// Access is one permission the platform needs before it writes; the type and the
// review live in internal/kube, so bootstrap, the per-host TLS write and apply ask
// one question.
type Access = kube.Access

// gatewayManifest is the GatewayClass and Gateway the chart's HTTPRoutes attach to:
// install/platform/gateway/gateway.yaml, embedded, so box and the e2e cannot disagree.
var gatewayManifest = gatewayassets.Manifest

// gatewayObjects is what box applies on every run: the namespace, the Gateway on the
// chosen class, and -- only when box installs Envoy Gateway -- the class box owns. The
// class is the only field that varies.
func gatewayObjects(class string, withClass bool) ([]map[string]any, error) {
	docs, err := ParseManifests(gatewayManifest)
	if err != nil {
		return nil, fmt.Errorf("the Gateway manifest: %w", err)
	}
	out := make([]map[string]any, 0, len(docs))
	for _, doc := range docs {
		kind, _, _ := objectMeta(doc)
		if kind == "GatewayClass" && !withClass {
			continue
		}
		if kind == "Gateway" {
			spec, _ := doc["spec"].(map[string]any)
			if spec == nil {
				return nil, errors.New("the Gateway manifest: the Gateway has no spec")
			}
			spec["gatewayClassName"] = class
		}
		out = append(out, doc)
	}
	return out, nil
}

// admissionPolicy is install/platform/admission/policy.yaml, embedded: internal/admission's
// tests read the file by path, so one definition serves both.
var admissionPolicy = admissionassets.Policy

// issuerManifest is the two ClusterIssuers root owns. It names Let's Encrypt's
// production directory; issuerObjects points it elsewhere only for a development run.
var issuerManifest = certmanagerassets.Issuers

// issuerNames is how the plan and the tests name the issuers, the root and the anchor.
const (
	LetsEncryptIssuer = "s5n-letsencrypt"
	SelfSignedIssuer  = "s5n-selfsigned"
	// BootstrapIssuer signs the root Certificate and nothing else.
	BootstrapIssuer = "s5n-bootstrap"
	// RootCertificateName is box's root Certificate, whose Secret the CA issuer signs
	// with.
	RootCertificateName = "s5n-root-ca"
	// RootSecretName is that Certificate's Secret: cert-manager's default,
	// spec.secretName, written in the manifest as the same name.
	RootSecretName = "s5n-root-ca"
	// HostCAName is the ConfigMap root's run leaves in a seedbox's namespace
	// for an app that has to trust the box's own certificate, and HostCAKey is
	// its one key: the root certificate, never a key.
	HostCAName = "s5n-host-ca"
	HostCAKey  = "ca.crt"
)

// clusterIssuerKind is the kind of the three issuers in roster form.
const clusterIssuerKind = "ClusterIssuer"

// issuerWaves splits the issuer manifest into the two applies root's step
// makes: everything the root Certificate needs to exist, and the CA issuer that
// signs with it. The bootstrap issuer is a ClusterIssuer and the root is a
// Certificate in cert-manager, so they are two kinds in one wave; what makes
// the waves matter is the wait between them, not the kinds.
//
// Splitting here rather than at plan time keeps one Step and one line of box's
// output for the whole issuer step, and keeps the ordering next to the reason.
type issuerWaves struct {
	// beforeRoot is the Let's Encrypt issuer, the bootstrap issuer and the
	// root Certificate: the ACME issuer has nothing to wait for, and it is
	// applied with the rest so one webhook retry covers all of them.
	beforeRoot []map[string]any
	// ca is s5n-selfsigned: the issuer every host's Certificate names.
	ca []map[string]any
}

// splitIssuers sorts the manifest's documents into the waves, in file order
// inside each. A document it does not recognise is a manifest box cannot
// install and is refused rather than applied into the wrong wave.
func splitIssuers(docs []map[string]any) (issuerWaves, error) {
	var w issuerWaves
	for _, doc := range docs {
		kind, _, name := objectMeta(doc)
		switch {
		case kind == clusterIssuerKind && name == SelfSignedIssuer:
			w.ca = append(w.ca, doc)
		case kind == clusterIssuerKind && (name == LetsEncryptIssuer || name == BootstrapIssuer):
			w.beforeRoot = append(w.beforeRoot, doc)
		case kind == "Certificate" && name == RootCertificateName:
			w.beforeRoot = append(w.beforeRoot, doc)
		default:
			return issuerWaves{}, fmt.Errorf("the cert-manager issuers manifest: %s %s is not one of box's", kind, name)
		}
	}
	if len(w.ca) == 0 {
		return issuerWaves{}, errors.New("the cert-manager issuers manifest: " + SelfSignedIssuer + " is missing")
	}
	if len(w.beforeRoot) < 2 {
		return issuerWaves{}, errors.New("the cert-manager issuers manifest: the Let's Encrypt issuer, the bootstrap issuer and the root Certificate are not all there")
	}
	return w, nil
}

// issuerObjects is the ClusterIssuers box applies on every run. acmeServer is
// empty in a real run, which leaves the manifest's Let's Encrypt directory as
// written. A development run (the e2e's Pebble) names another directory, and
// that ACME endpoint is a test server with its own self-signed certificate, so
// the issuer is marked to skip verifying the endpoint's TLS. It is a per-issuer
// field on the test issuer only; production keeps verification on.
func issuerObjects(acmeServer string) ([]map[string]any, error) {
	docs, err := ParseManifests(issuerManifest)
	if err != nil {
		return nil, fmt.Errorf("the cert-manager issuers manifest: %w", err)
	}
	if acmeServer == "" {
		return docs, nil
	}
	found := false
	for _, doc := range docs {
		kind, _, name := objectMeta(doc)
		if kind != clusterIssuerKind || name != LetsEncryptIssuer {
			continue
		}
		spec, _ := doc["spec"].(map[string]any)
		acme, _ := spec["acme"].(map[string]any)
		if acme == nil {
			return nil, errors.New("the cert-manager issuers manifest: s5n-letsencrypt has no acme spec")
		}
		acme["server"] = acmeServer
		acme["skipTLSVerify"] = true
		found = true
	}
	if !found {
		return nil, errors.New("the cert-manager issuers manifest: s5n-letsencrypt is missing")
	}
	return docs, nil
}

// poolObjects is MetalLB's address pool: the node's own addresses, which is the
// docs/architecture.md decision -- no extra address, no extra ARP, no cloud integration.
// The L2 advertisement is what makes the speaker answer for them.
func poolObjects(prefixes []string) ([]map[string]any, error) {
	return ParseManifests([]byte(fmt.Sprintf(`apiVersion: metallb.io/v1beta1
kind: IPAddressPool
metadata:
  name: %s
  namespace: %s
spec:
  addresses:
    - %s
---
apiVersion: metallb.io/v1beta1
kind: L2Advertisement
metadata:
  name: %s
  namespace: %s
spec:
  ipAddressPools:
    - %s
`, MetalLBPoolName, MetalLBNamespace, strings.Join(prefixes, "\n    - "), MetalLBL2Name, MetalLBNamespace, MetalLBPoolName)))
}

func hostPrefixes(addresses []string) []string {
	out := make([]string, len(addresses))
	for i, a := range addresses {
		out[i] = a + "/32"
		if strings.Contains(a, ":") {
			out[i] = a + "/128"
		}
	}
	return out
}

// PreferDualStack leaves Envoy listening on IPv4 only:
// https://github.com/envoyproxy/gateway/blob/v1.10.1/internal/gatewayapi/listener.go#L334
func dualStackGateway() ([]map[string]any, error) {
	return ParseManifests([]byte(fmt.Sprintf(`apiVersion: %[1]s/v1alpha1
kind: EnvoyProxy
metadata:
  name: s5n-dual-stack
  namespace: %[2]s
  labels:
    %[4]s: %[5]s
    %[6]s: %[7]s
spec:
  ipFamily: DualStack
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: %[3]s
  namespace: %[2]s
spec:
  infrastructure:
    parametersRef:
      group: %[1]s
      kind: EnvoyProxy
      name: s5n-dual-stack
`, envoyGatewayGroup, GatewayNamespace, GatewayName, kube.PartOfLabel, kube.PartOf, kube.ManagedByLabel, kube.ManagedBy)))
}

// ParseManifests splits a multi-document YAML/JSON manifest into the objects
// box applies. It decodes the way the API server does (YAML to JSON types), so
// a manifest that parses here is one the cluster can read.
func ParseManifests(raw []byte) ([]map[string]any, error) {
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	var out []map[string]any
	for {
		var obj map[string]any
		err := dec.Decode(&obj)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("manifest: %w", err)
		}
		if len(obj) == 0 {
			continue
		}
		if kind, _ := obj["kind"].(string); kind == "" {
			return nil, errors.New("manifest: a document has no kind")
		}
		out = append(out, obj)
	}
	if len(out) == 0 {
		return nil, errors.New("manifest: no objects")
	}
	return out, nil
}

// objectMeta reads the name, namespace and kind of a decoded manifest. It is
// what box's output and tests use; the cluster client maps the kind itself.
func objectMeta(obj map[string]any) (kind, namespace, name string) {
	kind, _ = obj["kind"].(string)
	meta, _ := obj["metadata"].(map[string]any)
	if meta == nil {
		return kind, "", ""
	}
	namespace, _ = meta["namespace"].(string)
	name, _ = meta["name"].(string)
	return kind, namespace, name
}
