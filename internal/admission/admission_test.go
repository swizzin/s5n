package admission

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// decodeAll parses a multi-document YAML stream into plain values, so the parity
// test compares objects and not indentation or style.
func decodeAll(t *testing.T, what string, data []byte) []any {
	t.Helper()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var docs []any
	for {
		var doc any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("%s: parse: %v", what, err)
		}
		if doc == nil {
			continue
		}
		docs = append(docs, doc)
	}
	return docs
}

func readFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

// Each golden is the output of the Python renderer this package replaced. The
// first renders the real chart, so re-blessing an image fails here on purpose:
// regenerate the golden and say so in the commit.
func TestRenderMatchesThePreviousRenderer(t *testing.T) {
	cases := []struct {
		name   string
		chart  string
		grant  Grant
		golden string
	}{
		{
			name:   "the e2e's own input, on the real chart",
			chart:  "../../charts/s5n",
			grant:  Grant{Namespace: "seedbox", Allowed: []string{AllAllowed}, NodePorts: []NodePort{{Port: 31111}}, ServiceType: "NodePort", PUID: 1000, PGID: 1000},
			golden: "testdata/golden/seedbox-nodeport.yaml",
		},
		{
			name:   "two apps on one repository, LoadBalancer",
			chart:  "testdata/charts/dedupe",
			grant:  Grant{Namespace: "example-user", Allowed: []string{AllAllowed}, NodePorts: []NodePort{{Port: 30500}}, ServiceType: "LoadBalancer", PUID: 1000, PGID: 1000},
			golden: "testdata/golden/example-user-loadbalancer.yaml",
		},
		{
			name:   "one repository, ClusterIP",
			chart:  "testdata/charts/clusterip",
			grant:  Grant{Namespace: "example-media", Allowed: []string{AllAllowed}, NodePorts: []NodePort{{Port: 31999}}, ServiceType: "ClusterIP", PUID: 1000, PGID: 1000},
			golden: "testdata/golden/example-media-clusterip.yaml",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			docs, err := RenderChart(tc.chart, tc.grant)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			out, err := docs.YAML()
			if err != nil {
				t.Fatalf("yaml: %v", err)
			}
			got := decodeAll(t, "go", out)
			want := decodeAll(t, "golden", readFixture(t, tc.golden))
			if len(got) != len(want) {
				t.Fatalf("%d objects, want %d\ngot:\n%s", len(got), len(want), out)
			}
			for i := range want {
				if reflect.DeepEqual(got[i], want[i]) {
					continue
				}
				gotYAML, _ := yaml.Marshal(got[i])
				wantYAML, _ := yaml.Marshal(want[i])
				t.Errorf("document %d differs\n--- go:\n%s\n--- golden:\n%s", i, gotYAML, wantYAML)
			}
		})
	}
}

func TestRepositoriesDedupesAndSorts(t *testing.T) {
	// Dedupe then sort: a re-render of unchanged input has to produce the same
	// string, or every `kubectl apply` rewrites the params.
	got, err := Repositories(readFixture(t, "testdata/charts/dedupe/variants.yaml"))
	if err != nil {
		t.Fatalf("repositories: %v", err)
	}
	want := []string{
		"registry.example.com/seedbox/arr",
		"registry.example.com/seedbox/arr-alt",
		"registry.example.com/seedbox/qbittorrent",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("repositories = %v, want %v", got, want)
	}
}

// A tag without a digest is still a variant, and a repo-less variant stays in
// the table so update can see it is there.
func TestImagesReadsEveryVariant(t *testing.T) {
	got, err := Images(readFixture(t, "testdata/charts/dedupe/variants.yaml"))
	if err != nil {
		t.Fatalf("images: %v", err)
	}
	if v := got["qbittorrent"]["default"]; v.Repository != "registry.example.com/seedbox/qbittorrent" ||
		v.Tag != "5.3.0" || v.Digest != "sha256:1111111111111111111111111111111111111111111111111111111111111111" {
		t.Fatalf("qbittorrent.default = %+v", v)
	}
	if v := got["radarr"]["alt"]; v.Repository != "registry.example.com/seedbox/arr-alt" || v.Digest != "" {
		t.Fatalf("radarr.alt = %+v, want its repository with no digest", v)
	}
	if len(got) != 3 {
		t.Fatalf("apps = %d, want 3", len(got))
	}
}

func TestRenderRejectsBadInput(t *testing.T) {
	variants := readFixture(t, "testdata/charts/clusterip/variants.yaml")
	good := Grant{Namespace: "example-user", Allowed: []string{AllAllowed}, NodePorts: []NodePort{{Port: 30000}}, ServiceType: "NodePort", PUID: 1000, PGID: 1000}
	cases := []struct {
		name   string
		mutate func(*Grant)
		want   string
	}{
		{"empty namespace", func(g *Grant) { g.Namespace = "" }, `namespace ""`},
		{"uppercase namespace", func(g *Grant) { g.Namespace = "Seedbox" }, `"Seedbox"`},
		{"underscore in namespace", func(g *Grant) { g.Namespace = "example_user" }, `"example_user"`},
		{"leading dash", func(g *Grant) { g.Namespace = "-example" }, `"-example"`},
		{"trailing dash", func(g *Grant) { g.Namespace = "example-" }, `"example-"`},
		{"64-character namespace", func(g *Grant) { g.Namespace = strings.Repeat("a", 64) }, strings.Repeat("a", 64)},
		{"port below the range", func(g *Grant) { g.NodePorts = []NodePort{{Port: 29999}} }, "29999"},
		{"port above the range", func(g *Grant) { g.NodePorts = []NodePort{{Port: 32768}} }, "32768"},
		{"port zero", func(g *Grant) { g.NodePorts = []NodePort{{Port: 0}} }, "nodePort 0 "},
		{"one good port and one bad", func(g *Grant) { g.NodePorts = []NodePort{{Port: 30000}, {Port: 1}} }, "nodePort 1 "},
		{"ExternalName", func(g *Grant) { g.ServiceType = "ExternalName" }, `"ExternalName"`},
		{"lowercase type", func(g *Grant) { g.ServiceType = "nodeport" }, `"nodeport"`},
		{"empty type", func(g *Grant) { g.ServiceType = "" }, `""`},
		// A pod runs as a 32-bit id, so a grant naming root or anything wider is
		// refused rather than rendered into params no policy can satisfy.
		{"puid zero", func(g *Grant) { g.PUID = 0 }, "puid 0 "},
		{"puid negative", func(g *Grant) { g.PUID = -1 }, "puid -1 "},
		{"puid above 32 bits", func(g *Grant) { g.PUID = 2147483648 }, "puid 2147483648 "},
		{"pgid zero", func(g *Grant) { g.PGID = 0 }, "pgid 0 "},
		{"pgid above 32 bits", func(g *Grant) { g.PGID = 2147483648 }, "pgid 2147483648 "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := good
			tc.mutate(&g)
			_, err := Render(variants, g)
			if err == nil {
				t.Fatalf("rendered a grant with %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not name the bad input %q", err, tc.want)
			}
		})
	}
}

// A grant narrowed to one app blesses its repository alone, plus box's own image,
// and carries only its node ports: a namespace's kubeconfig cannot start an app
// the grant does not allow.
func TestANarrowedGrantBlessesOnlyItsApps(t *testing.T) {
	docs, err := Render(readFixture(t, "testdata/charts/dedupe/variants.yaml"), Grant{
		Namespace:   "example-user",
		Allowed:     []string{"sonarr"},
		NodePorts:   []NodePort{{App: "qbittorrent", Port: 30000}, {App: "sonarr", Port: 30001}},
		ServiceType: "NodePort",
		PUID:        1000,
		PGID:        1000,
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if got, want := docs.Params.Data.BlessedRepositories, "registry.example.com/seedbox/arr"; got != want {
		t.Fatalf("blessedRepositories = %q, want %q", got, want)
	}
	if got, want := docs.Params.Data.NodePorts, "30001"; got != want {
		t.Fatalf("nodePorts = %q, want only the allowed app's %q", got, want)
	}
}

// Every node port the grant assigns is in the params, and one a box does not
// assign is not: a namespace can publish exactly what it was given.
func TestEachGrantedNodePortIsInTheParams(t *testing.T) {
	variants := readFixture(t, "testdata/charts/clusterip/variants.yaml")
	docs, err := Render(variants, Grant{
		Namespace:   "example-user",
		Allowed:     []string{AllAllowed},
		NodePorts:   []NodePort{{Port: 30000}, {Port: 30081}},
		ServiceType: "NodePort",
		PUID:        1000,
		PGID:        1000,
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if got := docs.Params.Data.NodePorts; got != "30000,30081" {
		t.Fatalf("nodePorts = %q, want both ports in the order given", got)
	}

	// A box that enables no app exposing a port assigns none, and the params say so
	// rather than carrying a number the CEL would admit.
	none, err := Render(variants, Grant{Namespace: "example-user", Allowed: []string{AllAllowed}, ServiceType: "NodePort", PUID: 1000, PGID: 1000})
	if err != nil {
		t.Fatalf("render with no node ports: %v", err)
	}
	if got := none.Params.Data.NodePorts; got != "" {
		t.Fatalf("nodePorts = %q, want empty", got)
	}
}

// The chart owns variants.yaml, so a file this cannot read is a chart bug: the
// render refuses rather than writing params with a partial blessed list.
func TestRenderRejectsBadVariants(t *testing.T) {
	grant := Grant{Namespace: "example-user", Allowed: []string{AllAllowed}, NodePorts: []NodePort{{Port: 30000}}, ServiceType: "NodePort", PUID: 1000, PGID: 1000}
	cases := []struct {
		name     string
		variants string
		want     string
	}{
		{"empty", "", "is empty"},
		{"whitespace only", "  \n\t\n", "is empty"},
		{"comments only", "# nothing here\n", "names no repositories"},
		{"not YAML", "apps: [\n", "variants.yaml"},
		{"top level a list", "- plex\n", "variants.yaml"},
		{"top level a string", "plex\n", "variants.yaml"},
		{"app is a string", "plex: registry.example.com/plex\n", `app "plex" is not a map`},
		{"variant is a string", "plex:\n  default: registry.example.com/plex\n", "plex.default is not a variant"},
		{"no repository", "plex:\n  default:\n    tag: \"1.43.5\"\n", "names no repositories"},
		{"empty repository", "plex:\n  default:\n    repository: \"\"\n", "names no repositories"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Render([]byte(tc.variants), grant)
			if err == nil {
				t.Fatal("rendered variants that name nothing")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not say %q", err, tc.want)
			}
		})
	}
}

// The tenancy invariant: a cluster-scoped binding, selecting by the namespace's
// own name label, reading params from root's namespace, denying when they are
// gone.
func TestBindingsSelectExactlyTheNamespace(t *testing.T) {
	g := Grant{Namespace: "example-user", Allowed: []string{AllAllowed}, NodePorts: []NodePort{{Port: 31111}}, ServiceType: "NodePort", PUID: 1000, PGID: 1000}
	docs, err := Render(readFixture(t, "testdata/charts/clusterip/variants.yaml"), g)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if docs.Params.Metadata.Namespace != ParamsNamespace {
		t.Errorf("params namespace = %q, want %q", docs.Params.Metadata.Namespace, ParamsNamespace)
	}
	if name := docs.Params.Metadata.Name; name != "s5n-grant-example-user" {
		t.Errorf("params name = %q", name)
	}
	if len(docs.Bindings) != 5 {
		t.Fatalf("%d bindings, want 5", len(docs.Bindings))
	}
	for i, wantPolicy := range []string{"s5n-blessed-images", "s5n-granted-service", "s5n-granted-ids", "s5n-no-login-changes", "s5n-no-auth-routes"} {
		b := docs.Bindings[i]
		if b.Spec.PolicyName != wantPolicy {
			t.Errorf("binding %d policy = %q, want %q", i, b.Spec.PolicyName, wantPolicy)
		}
		if b.Metadata.Namespace != "" {
			t.Errorf("binding %s is namespaced %q: it must be cluster-scoped", b.Metadata.Name, b.Metadata.Namespace)
		}
		if !reflect.DeepEqual(b.Spec.ValidationActions, []string{"Deny"}) {
			t.Errorf("binding %s actions = %v", b.Metadata.Name, b.Spec.ValidationActions)
		}
		if wantPolicy == "s5n-no-login-changes" || wantPolicy == "s5n-no-auth-routes" {
			// Neither policy reads params; binding one to a ConfigMap would make a
			// rule that needs none depend on one.
			if b.Spec.ParamRef != nil {
				t.Errorf("binding %s reads params %+v, but its policy has none", b.Metadata.Name, b.Spec.ParamRef)
			}
		} else if b.Spec.ParamRef == nil {
			t.Errorf("binding %s reads no params; its policy needs the grant's", b.Metadata.Name)
		} else {
			if b.Spec.ParamRef.Name != docs.Params.Metadata.Name || b.Spec.ParamRef.Namespace != ParamsNamespace {
				t.Errorf("binding %s reads params %s/%s, want %s/%s", b.Metadata.Name,
					b.Spec.ParamRef.Namespace, b.Spec.ParamRef.Name, ParamsNamespace, docs.Params.Metadata.Name)
			}
			if b.Spec.ParamRef.ParameterNotFoundAction != "Deny" {
				t.Errorf("binding %s admits on missing params", b.Metadata.Name)
			}
		}
		exprs := b.Spec.MatchResources.NamespaceSelector.MatchExpressions
		if len(exprs) != 1 || exprs[0].Key != labelSelectorKey || exprs[0].Operator != "In" ||
			!reflect.DeepEqual(exprs[0].Values, []string{g.Namespace}) {
			t.Errorf("binding %s selects %+v, want namespace %q only", b.Metadata.Name, exprs, g.Namespace)
		}
	}
}

// Fails when policy.yaml stops reading a key this writes: the params object and
// the policies move together, and nothing else would notice a renamed key.
func TestPolicyReadsTheseParams(t *testing.T) {
	policy := string(readFixture(t, "../../install/platform/admission/policy.yaml"))
	for _, want := range []string{
		`params.data.blessedRepositories.split(',')`,
		"params.data.serviceType",
		"params.data.nodePorts.split(',')",
		"params.data.puid",
		"params.data.pgid",
	} {
		if !strings.Contains(policy, want) {
			t.Errorf("policy.yaml no longer reads %q: this package writes it", want)
		}
	}
}

// A bad namespace is not a variants.yaml problem, and a bad variants.yaml names
// the file it read.
func TestRenderChartKeepsTheBadInputAndTheBadChartApart(t *testing.T) {
	chart := t.TempDir()
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(chart, "variants.yaml"), []byte(content), 0o600); err != nil {
			t.Fatalf("write variants: %v", err)
		}
	}
	write("plex:\n  default:\n    repository: registry.example.com/plex\n")
	_, err := RenderChart(chart, Grant{Namespace: "NotALabel", Allowed: []string{AllAllowed}, NodePorts: []NodePort{{Port: 30001}}, ServiceType: "NodePort", PUID: 1000, PGID: 1000})
	if err == nil {
		t.Fatal("rendered a namespace that is not a DNS label")
	}
	if strings.Contains(err.Error(), "variants.yaml") {
		t.Fatalf("bad namespace reported as a chart problem: %v", err)
	}
	write("apps: [\n")
	_, err = RenderChart(chart, Grant{Namespace: "example-user", Allowed: []string{AllAllowed}, NodePorts: []NodePort{{Port: 30001}}, ServiceType: "NodePort", PUID: 1000, PGID: 1000})
	if err == nil {
		t.Fatal("rendered a variants.yaml that does not parse")
	}
	if want := filepath.Join(chart, "variants.yaml"); !strings.Contains(err.Error(), want) {
		t.Fatalf("bad variants reported as %v, want it to name %s", err, want)
	}
}

// The binding is only enforcement if the policy it names exists and refuses
// those writes; a rename on either side is a login a namespace can walk around.
func TestTheLoginPolicyIsInTheManifest(t *testing.T) {
	documents := decodeAll(t, "policy.yaml", readFixture(t, "../../install/platform/admission/policy.yaml"))
	var found map[string]any
	for _, raw := range documents {
		doc, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if doc["kind"] == "ValidatingAdmissionPolicy" && metaName(doc) == "s5n-no-login-changes" {
			found = doc
		}
	}
	if found == nil {
		t.Fatal("policy.yaml has no s5n-no-login-changes policy")
	}
	spec, _ := found["spec"].(map[string]any)
	constraints, _ := spec["matchConstraints"].(map[string]any)
	rules, _ := constraints["resourceRules"].([]any)
	if len(rules) != 3 {
		t.Fatalf("the login policy matches %d resource rules, want securitypolicies, envoyextensionpolicies and gateways", len(rules))
	}
	covered := map[string]bool{}
	for _, raw := range rules {
		rule, _ := raw.(map[string]any)
		resources, _ := rule["resources"].([]any)
		operations, _ := rule["operations"].([]any)
		for _, r := range resources {
			covered[fmt.Sprint(r)] = true
		}
		for _, op := range operations {
			switch fmt.Sprint(op) {
			case "CREATE", "UPDATE", "DELETE":
			default:
				t.Errorf("the login policy does not cover %v on %v", op, resources)
			}
		}
	}
	for _, want := range []string{"securitypolicies", "envoyextensionpolicies", "gateways"} {
		if !covered[want] {
			t.Errorf("the login policy does not cover %s", want)
		}
	}
	// The Lua filter is a v1alpha1 Envoy Gateway object: another group or version
	// would leave the one Envoy Gateway serves writable.
	for _, raw := range rules {
		rule, _ := raw.(map[string]any)
		if fmt.Sprint(rule["resources"]) != "[envoyextensionpolicies]" {
			continue
		}
		if fmt.Sprint(rule["apiGroups"]) != "[gateway.envoyproxy.io]" || fmt.Sprint(rule["apiVersions"]) != "[v1alpha1]" {
			t.Errorf("the Lua filter rule matches %v %v, want gateway.envoyproxy.io v1alpha1", rule["apiGroups"], rule["apiVersions"])
		}
	}
	if _, ok := spec["paramKind"]; ok {
		t.Error("the login policy declares a paramKind, but the rule reads no params")
	}
	validations, _ := spec["validations"].([]any)
	if len(validations) != 1 {
		t.Fatalf("validations = %v", validations)
	}
	validation, _ := validations[0].(map[string]any)
	if fmt.Sprint(validation["expression"]) != "false" {
		t.Errorf("the rule is %v, want an unconditional refusal", validation["expression"])
	}
}

// The policy must exist, cover every served HTTPRoute version, and refuse the
// three ways a path can reach /auth without spelling it: renaming it or dropping
// a version leaves a hole neither the chart nor the renderer would notice.
func TestTheAuthRoutePolicyIsInTheManifest(t *testing.T) {
	var found map[string]any
	for _, raw := range decodeAll(t, "policy.yaml", readFixture(t, "../../install/platform/admission/policy.yaml")) {
		doc, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if doc["kind"] == "ValidatingAdmissionPolicy" && metaName(doc) == "s5n-no-auth-routes" {
			found = doc
		}
	}
	if found == nil {
		t.Fatal("policy.yaml has no s5n-no-auth-routes policy")
	}
	spec, _ := found["spec"].(map[string]any)
	if _, ok := spec["paramKind"]; ok {
		t.Error("the auth-route policy declares a paramKind, but the rule reads no params")
	}
	constraints, _ := spec["matchConstraints"].(map[string]any)
	rules, _ := constraints["resourceRules"].([]any)
	if len(rules) != 1 {
		t.Fatalf("the auth-route policy matches %d resource rules, want one", len(rules))
	}
	rule, _ := rules[0].(map[string]any)
	versions := map[string]bool{}
	for _, v := range rule["apiVersions"].([]any) {
		versions[fmt.Sprint(v)] = true
	}
	// The Gateway API bundle box installs serves v1 and v1beta1; matching one only
	// leaves the other writable.
	for _, want := range []string{"v1", "v1beta1"} {
		if !versions[want] {
			t.Errorf("the auth-route policy does not match HTTPRoute %s", want)
		}
	}
	operations := map[string]bool{}
	for _, op := range rule["operations"].([]any) {
		operations[fmt.Sprint(op)] = true
	}
	if !operations["CREATE"] || !operations["UPDATE"] {
		t.Errorf("the auth-route policy operations = %v, want CREATE and UPDATE", rule["operations"])
	}
	if resources := fmt.Sprint(rule["resources"]); resources != "[httproutes]" {
		t.Errorf("the auth-route policy matches %v, want httproutes only", rule["resources"])
	}
	validations, _ := spec["validations"].([]any)
	if len(validations) != 3 {
		t.Fatalf("%d validations, want a regex, an /auth and a percent-encoded refusal", len(validations))
	}
	var expressions, messages []string
	for _, raw := range validations {
		v, _ := raw.(map[string]any)
		expressions = append(expressions, fmt.Sprint(v["expression"]))
		messages = append(messages, fmt.Sprint(v["message"]))
	}
	joined := strings.Join(expressions, "\n")
	for _, want := range []string{"PathPrefix", "Exact", "startsWith('/auth/')", "RegularExpression", "contains('%')", "has("} {
		if !strings.Contains(joined, want) {
			t.Errorf("the auth-route policy no longer checks %q", want)
		}
	}
	// The message the API server returns is what the e2e asserts; keep it.
	if !strings.Contains(strings.Join(messages, "\n"), "s5n: /auth is root's sign-in path; a seedbox route may not match it") {
		t.Errorf("the /auth refusal message changed: %v", messages)
	}
}

// metaName is one object's name, for the manifest assertions above.
func metaName(doc map[string]any) string {
	meta, _ := doc["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	return name
}

// theIDPolicy is policy.yaml's ids rule, or a failure: the e2e and the params both
// depend on it existing by that name.
func theIDPolicy(t *testing.T) map[string]any {
	t.Helper()
	for _, raw := range decodeAll(t, "policy.yaml", readFixture(t, "../../install/platform/admission/policy.yaml")) {
		doc, ok := raw.(map[string]any)
		if ok && doc["kind"] == "ValidatingAdmissionPolicy" && metaName(doc) == "s5n-granted-ids" {
			return doc
		}
	}
	t.Fatal("policy.yaml has no s5n-granted-ids policy")
	return nil
}

// policyField joins one expression field of a policy's variables or validations, so a
// rule can be checked as text without a CEL evaluator.
func policyField(spec map[string]any, list, field string) string {
	entries, _ := spec[list].([]any)
	var out []string
	for _, raw := range entries {
		entry, _ := raw.(map[string]any)
		out = append(out, fmt.Sprint(entry[field]))
	}
	return strings.Join(out, "\n")
}

// The ids policy must judge every pod shape including the `kubectl debug` subresource
// a rule for `pods` does not cover, and read both ids from the grant's params.
func TestTheIDPolicyIsInTheManifest(t *testing.T) {
	spec, _ := theIDPolicy(t)["spec"].(map[string]any)
	if paramKind, _ := spec["paramKind"].(map[string]any); fmt.Sprint(paramKind["kind"]) != "ConfigMap" {
		t.Fatalf("the ids policy reads no ConfigMap params: %v", spec["paramKind"])
	}
	constraints, _ := spec["matchConstraints"].(map[string]any)
	rules, _ := constraints["resourceRules"].([]any)
	covered := map[string]bool{}
	for _, raw := range rules {
		rule, _ := raw.(map[string]any)
		for _, r := range rule["resources"].([]any) {
			covered[fmt.Sprint(r)] = true
		}
		for _, op := range rule["operations"].([]any) {
			if fmt.Sprint(op) != "CREATE" && fmt.Sprint(op) != "UPDATE" {
				t.Errorf("the ids policy matches %v on %v", op, rule["resources"])
			}
		}
	}
	for _, want := range []string{"pods", "pods/ephemeralcontainers", "deployments", "statefulsets", "daemonsets", "replicasets", "jobs", "cronjobs"} {
		if !covered[want] {
			t.Errorf("the ids policy does not match %s", want)
		}
	}
}

// The effective value, not the declared one: a container's own id wins, else the pod's,
// and unset at both is refused because an image's own USER is not the grant's.
func TestTheIDPolicyChecksTheEffectiveIDs(t *testing.T) {
	spec, _ := theIDPolicy(t)["spec"].(map[string]any)
	variables := policyField(spec, "variables", "expression")
	for _, want := range []string{
		"int(params.data.puid)",
		"int(params.data.pgid)",
		"has(object.spec.jobTemplate)",
		"initContainers",
		"ephemeralContainers",
	} {
		if !strings.Contains(variables, want) {
			t.Errorf("the ids policy's variables no longer use %q", want)
		}
	}
	rules := policyField(spec, "validations", "expression")
	for _, want := range []string{
		"variables.containers.all(c,",
		"has(c.securityContext.runAsUser)",
		"variables.podspec.securityContext.runAsUser",
		"has(c.securityContext.runAsGroup)",
		"variables.podspec.securityContext.runAsGroup",
		"== variables.uid",
		"== variables.gid",
		"fsGroup",
		"supplementalGroups",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("the ids policy's rules no longer check %q", want)
		}
	}
	// The e2e asserts these strings, so a reword breaks it here first.
	messages := policyField(spec, "validations", "message")
	for _, want := range []string{
		"a container may only run as its seedbox's own uid",
		"a container may only run as its seedbox's own gid",
		"fsGroup may only be its seedbox's own gid",
		"supplementalGroups may only name its seedbox's own gid",
	} {
		if !strings.Contains(messages, want) {
			t.Errorf("no validation message says %q: %s", want, messages)
		}
	}
}

// A grant's params are what the ids policy reads, so the render must carry them:
// an unset pair would render as 0, which the policy refuses for every pod.
func TestParamsCarryTheIDs(t *testing.T) {
	g := Grant{Namespace: "example-user", Allowed: []string{AllAllowed}, NodePorts: []NodePort{{Port: 30000}}, ServiceType: "NodePort", PUID: 4321, PGID: 8765}
	docs, err := Render(readFixture(t, "testdata/charts/clusterip/variants.yaml"), g)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if docs.Params.Data.PUID != "4321" || docs.Params.Data.PGID != "8765" {
		t.Fatalf("params carry puid %q pgid %q, want the grant's 4321:8765", docs.Params.Data.PUID, docs.Params.Data.PGID)
	}
}
