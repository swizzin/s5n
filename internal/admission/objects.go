package admission

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Docs is what one grant renders to, in apply order: the params object, then the
// bindings.
type Docs struct {
	// Source names the variants file the blessed list came from, for the
	// generated-from note; empty writes no note.
	Source string
	// Params is the grant as policy params, in s5n-system.
	Params Params
	// Bindings are cluster-scoped and select exactly the grant's namespace.
	Bindings []Binding
}

// Params is the ConfigMap the policies read as paramKind. Its name is
// s5n-grant-<namespace>, so one namespace's grant cannot be read with another's.
type Params struct {
	APIVersion string     `yaml:"apiVersion"`
	Kind       string     `yaml:"kind"`
	Metadata   ObjectMeta `yaml:"metadata"`
	// Data is every value CEL reads through params.data.
	Data ParamsData `yaml:"data"`
}

// ParamsData is the grant as strings, because ConfigMap data is strings; the
// policy reads nodePorts with int(...) on each entry of the comma-separated form,
// the same shape blessedRepositories has.
type ParamsData struct {
	// BlessedRepositories is the comma-separated form CEL's split(',') reads,
	// sorted and deduped so a re-render of unchanged input is byte-identical.
	BlessedRepositories string `yaml:"blessedRepositories"`
	ServiceType         string `yaml:"serviceType"`
	// NodePorts is the comma-separated form CEL's split(',') reads. Empty is a grant
	// that assigns no node port: a namespace may then set none.
	NodePorts string `yaml:"nodePorts"`
	// PUID and PGID are the only user and group every container may run as, read
	// as int(params.data.puid) because ConfigMap data is a string.
	PUID string `yaml:"puid"`
	PGID string `yaml:"pgid"`
}

// Binding attaches one policy to one namespace with one params object. It is
// cluster-scoped on purpose: a binding in the user's namespace would be theirs to
// delete.
type Binding struct {
	APIVersion string      `yaml:"apiVersion"`
	Kind       string      `yaml:"kind"`
	Metadata   ObjectMeta  `yaml:"metadata"`
	Spec       BindingSpec `yaml:"spec"`
}

// BindingSpec is the subset of a binding's spec this package writes.
type BindingSpec struct {
	PolicyName        string   `yaml:"policyName"`
	ValidationActions []string `yaml:"validationActions"`
	// ParamRef is nil for a policy that reads no params: the login policy is a
	// constant rule, so binding it must not point at a ConfigMap.
	ParamRef       *ParamRef      `yaml:"paramRef,omitempty"`
	MatchResources MatchResources `yaml:"matchResources"`
}

// ParamRef says which object is the policy's params. parameterNotFoundAction
// Deny is what makes a deleted params object refuse writes instead of admitting
// them.
type ParamRef struct {
	Name                    string `yaml:"name"`
	Namespace               string `yaml:"namespace"`
	ParameterNotFoundAction string `yaml:"parameterNotFoundAction"`
}

// MatchResources narrows the policy to one namespace.
type MatchResources struct {
	NamespaceSelector LabelSelector `yaml:"namespaceSelector"`
}

// LabelSelector is the one selector form this package writes: matchExpressions,
// no matchLabels.
type LabelSelector struct {
	MatchExpressions []MatchExpression `yaml:"matchExpressions"`
}

// MatchExpression is one requirement in a label selector.
type MatchExpression struct {
	Key      string   `yaml:"key"`
	Operator string   `yaml:"operator"`
	Values   []string `yaml:"values"`
}

// ObjectMeta is the subset of object metadata these objects carry.
type ObjectMeta struct {
	Name      string            `yaml:"name"`
	Namespace string            `yaml:"namespace,omitempty"`
	Labels    map[string]string `yaml:"labels,omitempty"`
}

// labelSelectorKey is the label the API server sets on every namespace to its own
// name. The binding is cluster-scoped and the user cannot edit it, so selecting
// by that label selects that namespace and nothing else.
const labelSelectorKey = "kubernetes.io/metadata.name"

// grantDocs builds the objects for a validated grant, the repositories its apps
// bless and the node ports it may set. Split from Render so the shape is testable
// without re-deriving either list.
func grantDocs(repos []string, ports []int, g Grant) Docs {
	name := "s5n-grant-" + g.Namespace
	binding := func(bindingName, policy string, withParams bool) Binding {
		var params *ParamRef
		if withParams {
			params = &ParamRef{
				// Both policies that read params read this one object.
				Name:                    name,
				Namespace:               ParamsNamespace,
				ParameterNotFoundAction: "Deny",
			}
		}
		return Binding{
			APIVersion: "admissionregistration.k8s.io/v1",
			Kind:       "ValidatingAdmissionPolicyBinding",
			Metadata: ObjectMeta{
				Name:   bindingName,
				Labels: map[string]string{"app.kubernetes.io/part-of": "s5n"},
			},
			Spec: BindingSpec{
				PolicyName:        policy,
				ValidationActions: []string{"Deny"},
				ParamRef:          params,
				MatchResources: MatchResources{
					NamespaceSelector: LabelSelector{
						MatchExpressions: []MatchExpression{{
							Key:      labelSelectorKey,
							Operator: "In",
							Values:   []string{g.Namespace},
						}},
					},
				},
			},
		}
	}
	return Docs{
		Params: Params{
			APIVersion: "v1",
			Kind:       "ConfigMap",
			Metadata: ObjectMeta{
				Name:      name,
				Namespace: ParamsNamespace,
				Labels: map[string]string{
					"app.kubernetes.io/part-of": "s5n",
					"s5n.io/grant":              g.Namespace,
				},
			},
			Data: ParamsData{
				BlessedRepositories: strings.Join(repos, ","),
				ServiceType:         g.ServiceType,
				NodePorts:           joinPorts(ports),
				PUID:                fmt.Sprintf("%d", g.PUID),
				PGID:                fmt.Sprintf("%d", g.PGID),
			},
		},
		Bindings: []Binding{
			binding(name, "s5n-blessed-images", true),
			binding(name+"-service", "s5n-granted-service", true),
			// The ids are the grant's too: the params carry them, and a pod that ran
			// as another user would be outside the request one applies to.
			binding(name+"-ids", "s5n-granted-ids", true),
			// The login is root's, and a namespace-scoped kubeconfig with
			// namespace-admin rights could otherwise replace the SecurityPolicy and
			// route around it. The policy needs no params: it refuses outright.
			binding(name+"-login", "s5n-no-login-changes", false),
			// Neither does this one: Authelia serves /auth without a login, and
			// Gateway API would give a more specific route the request.
			binding(name+"-auth-route", "s5n-no-auth-routes", false),
		},
	}
}

// YAML writes the objects as a multi-document stream for `kubectl apply -f -`,
// with two-space indent because root reads it in a terminal.
func (d Docs) YAML() ([]byte, error) {
	var buf bytes.Buffer
	if d.Source != "" {
		fmt.Fprintf(&buf, "# Generated from %s; edit the chart, not this.\n", d.Source)
	}
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	docs := make([]any, 0, 1+len(d.Bindings))
	docs = append(docs, d.Params)
	for _, b := range d.Bindings {
		docs = append(docs, b)
	}
	for _, doc := range docs {
		if err := enc.Encode(doc); err != nil {
			return nil, fmt.Errorf("encode grant: %w", err)
		}
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("encode grant: %w", err)
	}
	return buf.Bytes(), nil
}

// joinPorts writes the grant's node ports the way CEL reads them: a comma between
// entries and nothing else, so a re-render of one grant is byte-identical.
func joinPorts(ports []int) string {
	parts := make([]string, len(ports))
	for i, port := range ports {
		parts[i] = strconv.Itoa(port)
	}
	return strings.Join(parts, ",")
}
