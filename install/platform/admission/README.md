# Admission: the grant, enforced by the cluster

A seedbox user holds a kubeconfig scoped to their own namespace. Anything box
refuses in a values file (`apps.*.image.repository`, a port, a grant key) can
still be written with `kubectl` or `helm`, so those refusals are not
enforcement on their own. These policies are the enforcement:

- **`s5n-blessed-images`** admits a Pod, or the pod template of a Deployment,
  StatefulSet, DaemonSet, ReplicaSet, Job or CronJob, only when every container,
  init container and ephemeral container image uses a repository in the params
  list. It also matches `pods/ephemeralcontainers`, the subresource
  `kubectl debug` writes to: a rule for `pods` alone does not cover a
  subresource, and an unguarded subresource would let a user run any image
  alongside an already-admitted pod.
- **`s5n-granted-service`** admits a Service only as ClusterIP or the granted
  type, and admits a `nodePort` only when it is one of the granted node ports. It
  refuses `spec.externalIPs` outright: a tenant who can set one can claim an
  arbitrary address and intercept traffic to it (CVE-2020-8554). `ExternalName`
  is never admitted either, because it is neither ClusterIP nor a type the
  grant can assign.
- **`s5n-granted-ids`** admits a pod only as the grant's own uid and gid. Pod
  Security `restricted` refuses uid 0 and nothing else, so the grant's pair is
  what keeps a pod from running as another user's: every
  container (`containers`, `initContainers`, `ephemeralContainers`) must have an
  *effective* `runAsUser` and `runAsGroup` equal to the grant's — the container's
  own value if it sets one, else the pod's — and an unset pair is refused,
  because the image's own `USER` is not the grant's. A pod's `fsGroup` and every
  entry of `supplementalGroups` must be the granted gid too: they decide the
  group the volumes' files take.
- **`s5n-no-auth-routes`** admits an HTTPRoute only when no path match can
  reach `/auth`, the sign-in path Authelia serves without a login. Gateway API
  serves the most specific route, so a user's `PathPrefix /auth/x` would win
  over root's portal route and be served unauthenticated. It refuses a
  `PathPrefix` or `Exact` path of `/auth` or under it, any
  `RegularExpression` path (a regex can reach `/auth` without spelling it) and
  any path containing `%` (a percent-encoded path can too). `/authx` and
  `/authority` stay admitted: Gateway API matches whole path segments, so
  neither reaches `/auth`.

Because a policy evaluates the whole Pod, a pod admitted before its namespace
was bound is held to the list on its next write: if it still runs an unblessed
image, every update to it is denied — `kubectl debug` included — until it is
replaced with a blessed pod. Those pods are therefore worth naming *before* the
binding exists, so `internal/admission` carries the same image rule in Go:
`UnblessedImages` takes the pods in a namespace and the blessed list and returns
every container a binding would strand, using the policy's own boundary test (a
tag or digest must follow the repository, so `…/s5n-evil` is not `…/s5n`).
No command calls it yet.

All use `failurePolicy: Fail`: a params object that is missing or a CEL error
refuses the write rather than admitting it.

## Where this lives and who installs it

`policy.yaml` is the platform layer, applied by root at `box bootstrap`, next to
the Gateway and MetalLB manifests. It is not part of `charts/s5n`: a release
stays namespace-scoped and carries no cluster RBAC.

The render is `internal/admission`: a chart directory and one grant in, the
objects below out, with no cluster access and no client-go. No box command calls it
yet; `hack/render-grant` is that same render as a command. For one user it prints:

1. `ConfigMap s5n-grant-<namespace>` in **`s5n-system`** — the grant as params:
   the blessed repositories, the granted Service type, the granted nodePorts, and
   the uid and gid its pods run as. Root owns `s5n-system`; a ConfigMap in the
   user's own namespace would be writable by them and enforce nothing.
2. cluster-scoped `ValidatingAdmissionPolicyBinding`s, one per policy,
   selecting exactly that namespace. Cluster-scoped objects are outside the
   user's namespace RBAC.

Root's own seedbox gets no binding: this is tenancy, not a cluster-wide image
policy. An unbound namespace admits what its own RBAC allows.

## One source of truth for the blessed list

The repository list is read from `charts/s5n/variants.yaml`, the same file
`_helpers.tpl` resolves every release image from. There is no second list:
adding an app means a values entry, its schema definition and its variants
entry, and the next params render carries it. `internal/admission` is that
render, and it is what `box` calls against the chart artifact it is about to
install; box must re-render the params on chart updates so a release that
blesses a new repository reaches existing seedboxes without a manual step.

A test renders the real `charts/s5n/variants.yaml` and compares the result with a
committed golden, so changing the variants list fails the suite until the golden
is regenerated: blessing another repository is a decision, not a side effect.

No box command applies a user's grant yet; the e2e does:

```sh
kubectl apply -f install/platform/admission/policy.yaml
go run ./hack/render-grant charts/s5n s5n-alice 31111 NodePort 1000 1000 | kubectl apply -f -
```
