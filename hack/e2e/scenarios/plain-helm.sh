# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
# ---- scenario: plain-helm ----------------------------------------------------
# The Helm guide followed by hand, with no box: Envoy Gateway on its defaults, Authelia
# with the rules the guide prints, and the chart with every app the guide opens a path of.
# box's Gateway refuses some addresses before the login sees them; here only the guide's
# rules and the apps' own keys stand in the way.
# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
plain_helm() {
  local guide=site/src/content/docs/guides/helm.mdx
  local apps app open behind path shape addr="" code jar="$WORK/portal-jar.txt" values=()

  # The table, one line per app: name|open paths|paths that keep the login.
  # shellcheck disable=SC2016 # Markdown's backticks, not an expansion
  sed -n '/^## Paths that bypass the login/,/^## /p' "$guide" |
    sed -n 's/^| `\([^`]*\)` |\([^|]*\)|\([^|]*\)|$/\1|\2|\3/p' | tr -d '`,' >"$WORK/open-paths"
  apps=$(python3 - "$WORK/open-paths" "$(go run ./hack/e2ecells)" <<'PY'
import json, sys
table = {line.split("|")[0] for line in open(sys.argv[1])}
cells = {c["app"]: c for c in json.loads(sys.argv[2])["include"]}
want = {name for name, c in cells.items() if c.get("clientPaths")}
if table != want:
    sys.exit(f"the guide opens {sorted(table)}, the catalog {sorted(want)}")
print(" ".join(sorted({a for name in want for a in cells[name]["apps"].split()})))
PY
) || { echo "could not read the guide's table"; fail=1; return 0; }
  log "plain Helm: ${apps}"

  install_metallb
  log "Envoy Gateway ${ENVOY_GATEWAY_VERSION}, on its defaults"
  $HELM upgrade --install envoy-gateway oci://docker.io/envoyproxy/gateway-helm \
    --version "$ENVOY_GATEWAY_VERSION" -n envoy-gateway-system --create-namespace \
    --wait --timeout 5m >/dev/null

  log "Authelia in front of the Gateway, with the guide's rules"
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=${DOMAIN}" \
    -addext "subjectAltName=DNS:${DOMAIN},DNS:*.${DOMAIN}" \
    -keyout "$WORK/tls.key" -out "$WORK/anchor.pem" 2>/dev/null
  plain_helm_login_config "$guide" >"$WORK/configuration.yml" || { fail=1; return 0; }
  $K create namespace s5n-gateway >/dev/null
  $K create namespace login >/dev/null
  $K -n s5n-gateway create secret tls edge --cert "$WORK/anchor.pem" --key "$WORK/tls.key" >/dev/null
  $K -n login create secret generic authelia --from-file=configuration.yml="$WORK/configuration.yml" \
    --from-file=users.yml="$WORK/users_database.yml" >/dev/null
  plain_helm_edge | $K apply -f - >/dev/null
  $K -n login rollout status deployment/authelia --timeout=180s ||
    { $K -n login logs deployment/authelia --tail=30 || true; fail=1; return 0; }

  log "the chart, with helm install"
  $K create namespace "$NS" >/dev/null
  plain_helm_claims | $K apply -f - >/dev/null
  cat >"$WORK/plain-values.yaml" <<YAML
auth: {edge: true}
login: ${LOGIN}
gateway: {host: ${DOMAIN}}
wiring: {image: {tag: ${IMAGE_TAG}}}
apps:
  qbittorrent: {enabled: false}
  sonarr: {enabled: false}
  radarr: {enabled: false}
  prowlarr: {enabled: false}
  seerr: {enabled: false}
  syncthing: {sync: {port: 30081}}
  jellyfin: {knownProxies: [10.244.0.0/16]}
  navidrome: {trustedProxies: [10.244.0.0/16]}
YAML
  values=(-f "$WORK/plain-values.yaml")
  for app in $apps; do
    cell_values "$app" "$WORK/plain-${app}.yaml" || { fail=1; return 0; }
    values+=(-f "$WORK/plain-${app}.yaml")
  done
  if ! $HELM install s5n charts/s5n -n "$NS" "${values[@]}" --wait --timeout 12m; then
    echo "helm install failed"
    $K -n "$NS" get pods -o wide || true
    $K -n "$NS" get events --field-selector type=Warning | tail -30 || true
    fail=1
    return 0
  fi

  for _ in $(seq 1 60); do
    addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}' 2>/dev/null || true)
    if [ -n "$addr" ] && [ "$(plain_helm_get "$addr" /syncthing/)" = login ]; then break; fi
    sleep 2
  done
  [ "$(plain_helm_get "$addr" /syncthing/)" = login ] ||
    { echo "the login never stood in front of ${addr:-no address}"; fail=1; return 0; }
  rm -f "$jar"
  portal_login "$jar" "$LOGIN" "$AUTHELIA_PASSWORD" "https://${DOMAIN}/syncthing/" "$addr" "$WORK/anchor.pem"
  code=$(plain_helm_get "$addr" /syncthing/ -b "$jar")
  echo "  /syncthing/ signed in (the login answered ${PORTAL_CODE}): ${code}"
  [ "$code" = 200 ] || { echo "a signed-in browser got ${code} from /syncthing/"; fail=1; }

  log "every path in the guide's table, and the addresses beside it"
  while IFS='|' read -r app open behind; do
    plain_helm_want login "/${app}/"
    for path in $behind; do
      for shape in "" / /x '?x=1' %3Fx; do plain_helm_want login "${path}${shape}"; done
    done
    for path in $open; do
      plain_helm_want app "${path%/}/x"
      for shape in x %3Bx %23x; do plain_helm_want login "${path%/}${shape}"; done
      case "$app" in
        # Their API is asked as /api?..., which Authelia can't tell from /api%3F. SABnzbd
        # sends an address it doesn't know to its own page, which needs the login.
        sabnzbd) plain_helm_want home "${path%/}%3Fx" ;;
        nzbhydra2) plain_helm_want refusal "${path%/}%3Fx" ;;
        *) plain_helm_want login "${path%/}%3Fx" ;;
      esac
    done
  done <"$WORK/open-paths"

  log "the apps' own keys"
  mkdir -p "$WORK/source"
  if migrate_forward "$NS" svc/nzbhydra2 5076; then
    curl -sS "http://127.0.0.1:${MIGRATE_PF_PORT}/nzbhydra2/internalapi/config/apiHelp" |
      python3 -c 'import json, sys; print(json.load(sys.stdin)["apiKey"])' >"$WORK/source/nzbhydra2.key" || fail=1
  else
    fail=1
  fi
  migrate_forward_stop
  while IFS='|' read -r app _; do
    assert_app_api_key "$app" "$DOMAIN" "/${app}" "$addr" || fail=1
  done <"$WORK/open-paths"
  # GHSA-w7rj-c39x-pmv9: without the Gateway's address, qui's own login was off.
  plain_helm_want refusal /qui/api/instances
  plain_helm_want refusal /qui/api/instances -H 'X-API-Key: not-the-key'
  plain_helm_want refusal /autobrr/api/config
  plain_helm_want refusal /autobrr/api/config -H 'X-API-Token: not-the-key'
  # Both believe Remote-User, which only the login may set.
  plain_helm_want refusal /calibre-web/opds
  code=$(plain_helm_get "$addr" /calibre-web/opds \
    -u "${LOGIN}:$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.calibre-web-user-password}' | base64 -d)")
  echo "  /calibre-web/opds with its password: ${code}"
  [ "$code" = 200 ] || { echo "/calibre-web/opds refused its own password (${code})"; fail=1; }
  plain_helm_get "$addr" /navidrome/rest/ping.view >/dev/null
  grep -q 'status="failed"' "$WORK/plain-body" ||
    { echo "/navidrome/rest/ping.view let in a request that only named an account"; head -c 300 "$WORK/plain-body"; fail=1; }
}

# plain_helm_get <address> <path> [curl arguments]: "login" when the answer is a redirect to
# it, or the status. Every request also names an account, as a caller who forges the login's
# header would.
plain_helm_get() {
  local addr=$1 path=$2 sent
  shift 2
  sent=$(curl -sS --path-as-is --max-time 30 -o "$WORK/plain-body" -w '%{http_code} %{redirect_url}' \
    -H 'Accept: text/html' -H "Remote-User: ${LOGIN}" --resolve "${DOMAIN}:443:${addr}" \
    --cacert "$WORK/anchor.pem" "$@" "https://${DOMAIN}${path}" 2>"$WORK/plain.err" || true)
  case "$sent" in
    "302 https://${DOMAIN}/auth/"*) echo login ;;
    "302 http://${DOMAIN}/sabnzbd/" | "302 https://${DOMAIN}/sabnzbd/") echo home ;;
    *) echo "${sent%% *}" ;;
  esac
}

# plain_helm_want <login|home|app|refusal> <path> [curl arguments]: app is any answer of the app's
# own, its errors too; refusal is one that gives nothing away.
plain_helm_want() {
  local want=$1 path=$2 got ok=no
  shift 2
  got=$(plain_helm_get "$addr" "$path" "$@")
  case "$want:$got" in
    login:login | home:home | refusal:40[0134]) ok=yes ;;
    app:login | app:000) ;;
    # NZBHydra2 answers 500 here with its key too.
    app:50*) case "$path" in /nzbhydra2/gettorrent/*) ok=yes ;; esac ;;
    app:*) ok=yes ;;
  esac
  echo "  ${path}: ${got}"
  [ "$ok" = yes ] || { echo "${path} gave ${got}, want ${want}"; fail=1; }
}

# plain_helm_login_config <guide>: Authelia's configuration around the guide's own rules.
plain_helm_login_config() {
  local rules
  # shellcheck disable=SC2016 # Markdown's backticks, not an expansion
  rules=$(sed -n '/^```yaml title="configuration.yml"$/,/^```$/p' "$1" | sed '/^```/d')
  grep -q '^access_control:' <<<"$rules" || { echo "the guide has no Authelia rules" >&2; return 1; }
  cat <<YAML
server:
  address: tcp://0.0.0.0:9091/auth
  endpoints: {authz: {ext-authz: {implementation: ExtAuthz}}}
authentication_backend:
  password_reset: {disable: true}
  file: {path: /etc/authelia/users.yml}
session:
  cookies: [{domain: ${DOMAIN}, authelia_url: 'https://${DOMAIN}/auth/'}]
storage:
  encryption_key: a-key-for-a-cluster-that-is-thrown-away
  local: {path: /config/db.sqlite3}
notifier: {filesystem: {filename: /config/notifications.txt}}
${rules//box.example.com/$DOMAIN}
YAML
}

# plain_helm_edge: the Gateway, Authelia, and the policy that asks it about every request.
plain_helm_edge() {
  cat <<YAML
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata: {name: eg}
spec: {controllerName: gateway.envoyproxy.io/gatewayclass-controller}
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: s5n, namespace: s5n-gateway}
spec:
  gatewayClassName: eg
  listeners:
    - name: https
      protocol: HTTPS
      port: 443
      tls: {certificateRefs: [{name: edge}]}
      allowedRoutes: {namespaces: {from: All}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: authelia, namespace: login}
spec:
  selector: {matchLabels: {app: authelia}}
  template:
    metadata: {labels: {app: authelia}}
    spec:
      enableServiceLinks: false
      securityContext: {runAsUser: 65532, runAsGroup: 65532, fsGroup: 65532}
      containers:
        - name: authelia
          image: ${AUTHELIA_IMAGE}
          args: [--config, /etc/authelia/configuration.yml]
          readinessProbe: {httpGet: {path: /auth/api/health, port: 9091}, periodSeconds: 2}
          volumeMounts:
            - {name: login, mountPath: /etc/authelia, readOnly: true}
            - {name: state, mountPath: /config}
      volumes:
        - {name: login, secret: {secretName: authelia}}
        - {name: state, emptyDir: {}}
---
apiVersion: v1
kind: Service
metadata: {name: authelia, namespace: login}
spec: {selector: {app: authelia}, ports: [{port: 9091}]}
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: authelia, namespace: login}
spec:
  parentRefs: [{name: s5n, namespace: s5n-gateway}]
  hostnames: [${DOMAIN}]
  rules:
    - matches: [{path: {type: PathPrefix, value: /auth}}]
      backendRefs: [{name: authelia, port: 9091}]
---
apiVersion: gateway.networking.k8s.io/v1beta1
kind: ReferenceGrant
metadata: {name: authelia, namespace: login}
spec:
  from: [{group: gateway.envoyproxy.io, kind: SecurityPolicy, namespace: s5n-gateway}]
  to: [{group: "", kind: Service, name: authelia}]
---
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: SecurityPolicy
metadata: {name: login, namespace: s5n-gateway}
spec:
  targetRefs: [{group: gateway.networking.k8s.io, kind: Gateway, name: s5n}]
  extAuth:
    http:
      backendRefs: [{name: authelia, namespace: login, port: 9091}]
      path: /api/authz/ext-authz/
      headersToBackend: [remote-user, remote-groups, remote-email, remote-name]
    headersToExtAuth: [accept, cookie, x-forwarded-proto]
    failOpen: false
---
# The login's own page can't ask for the login: a policy on its route replaces the Gateway's.
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: SecurityPolicy
metadata: {name: portal, namespace: login}
spec:
  targetRefs: [{group: gateway.networking.k8s.io, kind: HTTPRoute, name: authelia}]
  authorization: {defaultAction: Allow}
YAML
}

# plain_helm_claims: the two claims the guide asks for, over the node's own directories.
plain_helm_claims() {
  local name
  for name in data config; do
    cat <<YAML
---
apiVersion: v1
kind: PersistentVolume
metadata: {name: s5n-${name}}
spec:
  capacity: {storage: 10Gi}
  accessModes: [ReadWriteMany]
  storageClassName: ""
  claimRef: {namespace: ${NS}, name: s5n-${name}}
  hostPath: {path: /srv/s5n/${name}, type: Directory}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: s5n-${name}, namespace: ${NS}}
spec:
  accessModes: [ReadWriteMany]
  storageClassName: ""
  volumeName: s5n-${name}
  resources: {requests: {storage: 10Gi}}
YAML
  done
}
