package release

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"helm.sh/helm/v4/pkg/chart/common"
	commonutil "helm.sh/helm/v4/pkg/chart/common/util"
	"helm.sh/helm/v4/pkg/engine"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

type lookupCluster struct{ client dynamic.Interface }

func (c lookupCluster) GetClientFor(apiVersion, kind string) (dynamic.NamespaceableResourceInterface, bool, error) {
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil {
		return nil, false, err
	}
	resource := map[string]string{"Secret": "secrets", "Endpoints": "endpoints", "EndpointSlice": "endpointslices", "Service": "services"}[kind]
	return c.client.Resource(gv.WithResource(resource)), true, nil
}

func chartKeys(t *testing.T, held map[string]string, on ...string) map[string]string {
	t.Helper()
	var objects []runtime.Object
	if held != nil {
		data := map[string]any{}
		for k, v := range held {
			data[k] = base64.StdEncoding.EncodeToString([]byte(v))
		}
		objects = append(objects, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Secret",
			"metadata": map[string]any{"name": SecretName(), "namespace": "s5n-alice"}, "data": data,
		}})
	}
	apps := map[string]any{}
	for _, app := range []string{"jellyfin", "emby", "calibre-web", "navidrome", "deluge"} {
		apps[app] = map[string]any{"enabled": slices.Contains(on, app)}
	}
	apps["deluge"].(map[string]any)["thinClient"] = map[string]any{"enabled": true}
	chart := realChart(t)
	values, err := commonutil.ToRenderValuesWithSchemaValidation(chart.loaded, map[string]any{"apps": apps, "login": "alice"},
		common.ReleaseOptions{Name: ReleaseName, Namespace: "s5n-alice"}, common.DefaultCapabilities.Copy(), true)
	if err != nil {
		t.Fatal(err)
	}
	only := *chart.loaded
	only.Templates = slices.DeleteFunc(slices.Clone(only.Templates), func(f *common.File) bool {
		return f.Name != "templates/secret.yaml" && f.Name != "templates/_helpers.tpl"
	})
	out, err := engine.RenderWithClientProvider(&only, values, lookupCluster{dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), objects...)})
	if err != nil {
		t.Fatal(err)
	}
	var secret struct{ Data map[string][]byte }
	if err := yaml.Unmarshal([]byte(out["s5n/templates/secret.yaml"]), &secret); err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for _, key := range append([]string{SharedPasswordKey}, passwordKeys()...) {
		if v, ok := secret.Data[key]; ok {
			keys[key] = string(v)
		}
	}
	return keys
}

func passwordKeys() []string {
	keys := make([]string, len(appPasswords))
	for i, pw := range appPasswords {
		keys[i] = pw.key
	}
	return keys
}

func TestTheChartGivesEveryNewAccountOnePassword(t *testing.T) {
	fresh := chartKeys(t, nil, "jellyfin", "emby", "calibre-web", "navidrome", "deluge")
	shared := fresh[SharedPasswordKey]
	if len(shared) != 24 || len(fresh) != 1+len(appPasswords) {
		t.Fatalf("keys = %v, want one password of 24 characters under every key", fresh)
	}
	for key, got := range fresh {
		if got != shared {
			t.Errorf("%s = %q, want the app password %q", key, got, shared)
		}
	}
	if again := chartKeys(t, fresh, "jellyfin", "emby", "calibre-web", "navidrome", "deluge"); !reflect.DeepEqual(again, fresh) {
		t.Errorf("a second render = %v, want %v", again, fresh)
	}
	if none := chartKeys(t, nil); len(none) != 0 {
		t.Errorf("no app with an account rendered %v", none)
	}
}

func TestTheChartKeepsThePasswordsABoxHas(t *testing.T) {
	old := map[string]string{"jellyfin-user-password": "jellyfins-own", "deluge-thin-client-password": "deluges-own"}
	if got := chartKeys(t, old, "jellyfin", "deluge"); !reflect.DeepEqual(got, old) {
		t.Errorf("an upgrade rendered %v, want %v", got, old)
	}
	got := chartKeys(t, old, "jellyfin", "deluge", "navidrome")
	if got["jellyfin-user-password"] != "jellyfins-own" || got["deluge-thin-client-password"] != "deluges-own" {
		t.Errorf("installing Navidrome changed another app's password: %v", got)
	}
	if got[SharedPasswordKey] == "" || got["navidrome-user-password"] != got[SharedPasswordKey] {
		t.Errorf("Navidrome's password isn't the app password: %v", got)
	}
	held := map[string]string{SharedPasswordKey: "shared", "navidrome-user-password": "shared"}
	if got := chartKeys(t, held, "navidrome", "emby"); got["emby-user-password"] != "shared" {
		t.Errorf("Emby's password = %q, want the app password", got["emby-user-password"])
	}
}

func TestTheAppPasswordIsKnownOnceAnAccountHasIt(t *testing.T) {
	for _, c := range []struct {
		name   string
		held   map[string]string
		marker string
		known  bool
	}{
		{name: "a first app", held: map[string]string{}},
		{name: "apps with passwords of their own", held: map[string]string{"calibre-web-user-password": "calibres-own"}},
		{name: "an app that has it", held: map[string]string{SharedPasswordKey: "shared", "calibre-web-user-password": "shared"}, known: true},
		{name: "an app that kept its own account", held: map[string]string{SharedPasswordKey: "shared", "calibre-web-user-password": "shared"}, marker: CarriedPassword},
		{name: "no app left that has it", held: map[string]string{SharedPasswordKey: "shared"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, secret := passwordBox(t, "calibre-web", "navidrome")
			rewrite(t, f.grantPath, map[string]string{"puid: 1000": "puid: " + strconv.Itoa(os.Getuid())})
			secret.data = c.held
			secret.generate = map[string]string{SharedPasswordKey: "shared", "navidrome-user-password": "shared"}
			if c.held["calibre-web-user-password"] == "" {
				secret.generate["calibre-web-user-password"] = "shared"
			}
			if c.held["calibre-web-user-password"] != "" {
				dir := filepath.Join(f.configPath, "calibre-web")
				if err := errors.Join(os.MkdirAll(dir, 0o755), os.WriteFile(filepath.Join(dir, "app.db"), nil, 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			if c.marker != "" {
				dir := filepath.Join(f.configPath, "calibre-web")
				if err := os.WriteFile(filepath.Join(dir, PasswordMarker), []byte(c.marker), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			res, err := f.apply(t)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(res.Passwords, func(p AppPassword) bool { return p.App == "navidrome" })
			if i < 0 || !res.Passwords[i].Shared || res.Passwords[i].Known != c.known {
				t.Errorf("Passwords = %+v, want Navidrome on the app password, known %v", res.Passwords, c.known)
			}
		})
	}
}

func TestAnAppThatIsOffKeepsItsKey(t *testing.T) {
	held := map[string]string{SharedPasswordKey: "new", "emby-user-password": "embys"}
	if got := chartKeys(t, held, "navidrome"); got["emby-user-password"] != "embys" {
		t.Errorf("Emby off: %v, want its key kept", got)
	}
	if got := chartKeys(t, held, "emby"); got["emby-user-password"] != "embys" {
		t.Errorf("Emby on again: %v, want the password its account has", got)
	}
}

func TestAnAppTurnedOnAgainIsGivenOnlyAPasswordItTakes(t *testing.T) {
	for _, purged := range []bool{false, true} {
		f, secret := passwordBox(t, "emby")
		rewrite(t, f.grantPath, map[string]string{"puid: 1000": "puid: " + strconv.Itoa(os.Getuid())})
		secret.data = map[string]string{SharedPasswordKey: "new", "emby-user-password": "old"}
		secret.generate = map[string]string{"emby-user-password": "new"}
		dir := filepath.Join(f.configPath, "emby")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if !purged {
			if err := os.WriteFile(filepath.Join(dir, "users.db"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		res, err := f.apply(t)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := len(res.Passwords) == 1, purged; got != want {
			t.Errorf("purged %v: Passwords = %+v", purged, res.Passwords)
		}
		if want := map[bool]string{false: "old", true: "new"}[purged]; secret.data["emby-user-password"] != want {
			t.Errorf("purged %v: Emby's key = %q, want %q", purged, secret.data["emby-user-password"], want)
		}
	}
}
