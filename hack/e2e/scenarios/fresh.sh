# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
# ---- scenario: fresh --------------------------------------------------------
# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
fresh() {
  # The timer's units land in a directory this run names: the e2e is not root and this
  # host is not the box, so nothing may touch systemd (--unit-dir is the switch).
  UNIT_ARGS=(--unit-dir "$WORK/units")

  # ---- bootstrap 1: the platform and root's first install -------------------
  # The cluster has nothing, so the decision says install for each and bootstrap
  # applies all of it before configure writes root's files; --yes is the answer and the
  # configure half is the first install `box configure` prints on its own.
  #
  # MetalLB is the one step the plan cannot promise: the Gateway's own status settles
  # it after the confirm, and on a bare kind cluster nothing assigns an address, so
  # the question runs its 60 seconds and MetalLB follows. The ACME server and the DNS
  # entry come first, because bootstrap issues the host's certificate inside this run.
  install_pebble
  [ "$fail" = 0 ] || return 0
  # Pebble's root is this scenario's anchor: an ACME Secret carries no ca.crt.
  CA_ARGS=(--ca-file "$WORK/pebble-root.pem")
  # Every name the box serves: configure refuses an app name that does not answer where the domain does.
  patch_coredns "$node_ip" "$DOMAIN" "$PLEX_HOST" "$SEERR_HOST" "$PBH_HOST" "$JELLYFIN_HOST" ||
    { echo "could not patch CoreDNS for the box's names"; fail=1; return 0; }
  ACME_ARGS=(--acme-server "https://pebble.pebble.svc:14000/dir")

  # A person at the terminal: a fresh host is the one path that asks (docs/output.md).
  log "box bootstrap: the platform layer, then root's first install, one question"
  if bootstrap_guided "$WORK/bootstrap1.txt"; then
    cat "$WORK/bootstrap1.txt"
  else
    cat "$WORK/bootstrap1.txt"; fail=1
  fi
  # One question for both halves, with both plans before it, so a second question would
  # mean the release asked again inside the apply. The answer is the bare enter the pty
  # sends, which also proves which way the default cuts.
  questions=$(grep -cE '^\? install the platform and .+\? \[Y/n\] $' "$WORK/bootstrap1.txt") || true
  [ "$questions" = 1 ] ||
    { echo "a guided install asked ${questions} questions, want one: the platform and the seedbox together";
      grep -nE '\[y/[Nn]\]|\[Y/n\]' "$WORK/bootstrap1.txt"; fail=1; }
  if grep -qE '^(\? )?apply s5n in .+\? \[[yY]/[nN]\] ' "$WORK/bootstrap1.txt"; then
    echo "the release asked its own question after the one answer"
    fail=1
  fi
  # configure's answers are gathered first, and the notice address is one of them.
  plan_line=$(grep -nE '^ *\+ cert-manager ' "$WORK/bootstrap1.txt" | head -1 | cut -d: -f1) || true
  notice_line=$(grep -nF "Where should box post notices?" "$WORK/bootstrap1.txt" | head -1 | cut -d: -f1) || true
  question_line=$(grep -nE '^\? install the platform and .+\? \[Y/n\] ' "$WORK/bootstrap1.txt" | head -1 | cut -d: -f1) || true
  platform_row=$(grep -nE '^✓ Envoy Gateway ' "$WORK/bootstrap1.txt" | head -1 | cut -d: -f1) || true
  if [ -z "$plan_line" ] || [ -z "$question_line" ] || [ -z "$platform_row" ]; then
    echo "the transcript is missing the plan, the question or the first install row"
    fail=1
  elif [ "$plan_line" -ge "$question_line" ]; then
    echo "the plan was not shown before the question (plan ${plan_line}, question ${question_line})"
    fail=1
  elif [ "$question_line" -ge "$platform_row" ]; then
    echo "the platform was installed before the answer (question ${question_line}, row ${platform_row})"
    fail=1
  fi
  if [ -z "$notice_line" ] || [ "$notice_line" -ge "$question_line" ]; then
    echo "configure's own questions do not come before the one question (notices ${notice_line:-none}, question ${question_line})"
    fail=1
  fi
  # The plan has a line for what this run installs and what it cannot decide yet.
  grep -qF "+ cert-manager ${CERT_MANAGER_VERSION} · Envoy Gateway ${ENVOY_GATEWAY_VERSION}" "$WORK/bootstrap1.txt" ||
    { echo "the plan did not install cert-manager and Envoy Gateway at their pins"; fail=1; }
  grep -qF "? MetalLB ${METALLB_CHART_VERSION}, unless the Gateway gets an address without it" "$WORK/bootstrap1.txt" ||
    { echo "the plan did not print MetalLB as conditional"; fail=1; }
  # The first run installs, it does not verify.
  if grep -qF "= cert-manager" "$WORK/bootstrap1.txt"; then
    echo "bootstrap thought cert-manager was already installed on a fresh cluster"; fail=1
  fi
  # kind's cluster is not box's: the first apply proved its CNI enforces
  # NetworkPolicy before it installed an app, and the record keeps the answer.
  assert_netpol_proof "$WORK/bootstrap1.txt" "$WORK/cluster.yaml"
  # The folded sub-steps are in the log, in the order they are applied.
  bootstrap_log=$(box_log bootstrap)
  [ -n "$bootstrap_log" ] ||
    { echo "box bootstrap wrote no run log under ${BOX_LOG_DIR}"; find "${BOX_LOG_DIR}" -maxdepth 1 -name '*.log' 2>/dev/null | head; fail=1; }
  grep -qF "plan: + s5n Gateway and path policy, HTTP on :80" "$bootstrap_log" ||
    { echo "the log does not carry the Gateway's step"; fail=1; }
  grep -qF "plan: ? Gateway s5n-gateway/s5n getting an address" "$bootstrap_log" ||
    { echo "the log does not carry the Gateway's address as the question"; fail=1; }
  grep -qF "plan: ? IPAddressPool: node IP /32, L2" "$bootstrap_log" ||
    { echo "the log does not carry the MetalLB pool as conditional"; fail=1; }
  grep -qF "plan: + ClusterIssuers: Let's Encrypt, self-signed" "$bootstrap_log" ||
    { echo "the log does not carry root's ClusterIssuers"; fail=1; }
  # The Gateway's status decided the install and the address answered.
  grep -qF "the Gateway has no address (AddressNotAssigned) after waiting up to 15s; installing MetalLB" "$bootstrap_log" ||
    { echo "the Gateway's own status did not decide the install"; fail=1; }
  grep -qF "the Gateway answers on " "$bootstrap_log" ||
    { echo "box never checked that the Gateway's address answers from the host"; fail=1; }
  grep -qE "^✓ Gateway address  [0-9.]+ · " "$WORK/bootstrap1.txt" ||
    { echo "the Gateway has no row of its own on the screen"; fail=1; }
  grep -qE "^✓ MetalLB  " "$WORK/bootstrap1.txt" ||
    { echo "MetalLB has no row of its own on the screen"; fail=1; }
  $K -n cert-manager rollout status deploy/cert-manager --timeout=180s >/dev/null ||
    { echo "cert-manager's controller never rolled out"; fail=1; }
  $K -n cert-manager rollout status deploy/cert-manager-webhook --timeout=180s >/dev/null ||
    { echo "cert-manager's webhook never rolled out"; fail=1; }
  cm_args=$($K -n cert-manager get deploy cert-manager -o jsonpath='{.spec.template.spec.containers[0].args}')
  case "$cm_args" in
    *--config=*) ;;
    *) echo "cert-manager was installed without its controller configuration"; fail=1 ;;
  esac
  cm_config=$($K -n cert-manager get cm cert-manager -o jsonpath='{.data.config\.yaml}')
  case "$cm_config" in
    *"gatewayAPI:"*"enabled: true"*) ;;
    *) echo "cert-manager was installed without Gateway API support"; fail=1 ;;
  esac
  # Root's issuers follow the Gateway they solve through; the production one keeps Let's Encrypt.
  grep -qF "applied ClusterIssuers s5n-letsencrypt and s5n-selfsigned, and the root they sign with" "$bootstrap_log" ||
    { echo "box did not apply root's ClusterIssuers"; fail=1; }
  for issuer in s5n-letsencrypt s5n-selfsigned; do
    $K get clusterissuer "$issuer" >/dev/null 2>&1 ||
      { echo "ClusterIssuer ${issuer} was not applied"; fail=1; }
  done
  # This scenario's issuer points at Pebble below.
  acme_server=$($K get clusterissuer s5n-letsencrypt -o jsonpath='{.spec.acme.server}')
  [ "$acme_server" = "https://pebble.pebble.svc:14000/dir" ] ||
    { echo "s5n-letsencrypt points at ${acme_server}"; fail=1; }
  solver_ref=$($K get clusterissuer s5n-letsencrypt -o jsonpath='{.spec.acme.solvers[0].http01.gatewayHTTPRoute.parentRefs[0].sectionName}' || true)
  [ -z "$solver_ref" ] ||
    { echo "the HTTP-01 solver pins sectionName '${solver_ref}': it must attach to the generic http listener and each host's http-<host> listener"; fail=1; }

  # The configure half ran in the same process: root's first release, and the namespace box
  # created because the cluster had none. The chart was pulled from the registry, and
  # the default version means the ref names the version box selected.
  grep -qE "^✓ chart +s5n ${CHART_VERSION}$" "$WORK/bootstrap1.txt" ||
    { echo "box did not name the chart it pulled on the screen"; fail=1; }
  grep -qF "chart s5n ${CHART_VERSION} (${CHART_REPO}:${CHART_VERSION})" "$bootstrap_log" ||
    { echo "box did not pull ${CHART_REPO}:${CHART_VERSION}"; fail=1; }
  grep -q "first install" "$WORK/bootstrap1.txt" || { echo "no 'first install' line"; fail=1; }
  has_receipt "$WORK/bootstrap1.txt" || { echo "box did not report a healthy receipt"; fail=1; }
  # The wait shows one Job log line at a time; the whole log is the run log's.
  bootstrap_log=$(box_log bootstrap)
  [ -n "$bootstrap_log" ] ||
    { echo "box bootstrap wrote no run log under ${BOX_LOG_DIR}"; fail=1; }
  if [ -n "$bootstrap_log" ]; then
    grep -qE '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z  wiring Job log:$' "$bootstrap_log" ||
      { echo "the run log has no copy of the wiring Job's log: ${bootstrap_log}"; fail=1; }
    grep -qE '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z  +qbittorrent/ready: ok \([^)]*\)$' "$bootstrap_log" ||
      { echo "the run log's copy of the Job's log is not the Job's lines:"; grep -n "qbittorrent/ready" "$bootstrap_log" | head -3; fail=1; }
  fi
  # The peer port, and the three places that must agree: grant, Service, app preference.
  assert_torrent_port "first install"
  # The data path was empty before this run: the Job makes both trees before the Arr steps
  # need them. The music folder is the one exception: Navidrome's pod has to be ready
  # before the Job's hook runs, and it makes that folder itself before it scans, so the
  # Job finds it there and says so.
  for d in downloads/tv media/tv downloads/movies media/movies downloads/music media/music downloads/prowlarr; do
    got=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='data/dirs/$d'][0]" 2>/dev/null || echo missing)
    echo "  data/dirs/${d}: ${got}"
    case "$d:$got" in
      media/music:created|media/music:exists) ;;
      *:created) ;;
      *) echo "the wiring Job did not create data/dirs/${d}"; fail=1 ;;
    esac
  done
  # Created by the Job, so owned by the release's uid:gid.
  for d in /srv/s5n/data/downloads/tv /srv/s5n/data/media/tv; do
    got=$(docker exec "${CLUSTER}-control-plane" stat -c '%u:%g' "$d" 2>/dev/null || echo missing)
    echo "  ${d}: owner ${got}"
    [ "$got" = 1000:1000 ] || { echo "${d} is not owned by the release's uid:gid"; fail=1; }
  done
  # qui and autobrr keep their own user table, so the Job signs in with the chart's
  # account and registers their connections. PeerBanHelper's one downloader is ok only
  # once PBH's own status reports HEALTHY: its proof it logged in with the Job's
  # password.
  for step in qui/ready qui/login qui/instance autobrr/ready autobrr/login \
              autobrr/downloader/qbittorrent autobrr/downloader/sonarr autobrr/downloader/radarr \
              autobrr/downloader/lidarr pbh/ready pbh/downloader/qbittorrent \
              lidarr/downloadclient lidarr/rootfolder lidarr/hardlinks \
              prowlarr/application/lidarr prowlarr/downloadclient prowlarr/sabnzbd \
              qbittorrent/category/music qbittorrent/category/prowlarr \
              bazarr/ready bazarr/sonarr bazarr/radarr \
              sabnzbd/ready sabnzbd/data-contract \
              sabnzbd/category/tv sabnzbd/category/movies sabnzbd/category/music \
              sabnzbd/category/prowlarr \
              sonarr/sabnzbd radarr/sabnzbd lidarr/sabnzbd; do
    res=$(status_field "[s['result'] for s in d['steps'] if s['name']=='$step'][0]" 2>/dev/null || echo missing)
    detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='$step'][0]" 2>/dev/null || echo missing)
    echo "  ${step}: ${res} ${detail}"
    [ "$res" = ok ] || { echo "${step} is ${res}: the Job did not register this connection"; fail=1; }
    case "$step" in
      qui/ready | autobrr/ready | qui/login | autobrr/login | pbh/ready | bazarr/ready | sabnzbd/ready) ;;
      # The init container seals the download paths before the app starts; updated here would
      # be the seal not reaching it.
      sabnzbd/data-contract) [ "$detail" = unchanged ] || { echo "${step} was ${res} ${detail}, want unchanged on a fresh install"; fail=1; } ;;
      # SABnzbd ships tv and movies as suggestions with no directory, so the Job sets those.
      sabnzbd/category/tv | sabnzbd/category/movies)
        [ "$detail" = updated ] || { echo "${step} was ${res} ${detail}, want updated on a fresh install"; fail=1; } ;;
      # An Arr's hardlink setting is on in the image's defaults, so the row says unchanged.
      lidarr/hardlinks) ;;
      # A Bazarr side is settings, not an object: both start off, so the row says updated.
      bazarr/sonarr | bazarr/radarr)
        [ "$detail" = updated ] || { echo "${step} was ${res} ${detail}, want updated on a fresh install"; fail=1; } ;;
      *) [ "$detail" = created ] || { echo "${step} was ${res} ${detail}, want created on a fresh install"; fail=1; } ;;
    esac
  done
  # SABnzbd has no news server on a fresh install, so its UI opens the first-run
  # wizard: the receipt says so, once, with the page that fixes it, and is not failed.
  sab_servers_res=$(status_field "[s['result'] for s in d['steps'] if s['name']=='sabnzbd/servers'][0]" 2>/dev/null || true)
  sab_servers_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='sabnzbd/servers'][0]" 2>/dev/null || true)
  echo "  sabnzbd/servers: ${sab_servers_res} ${sab_servers_detail}"
  [ "$sab_servers_res" = pending ] ||
    { echo "sabnzbd/servers is ${sab_servers_res:-missing}, want pending on a box with no news server"; fail=1; }
  [ "$sab_servers_detail" = "add your news server at https://${DOMAIN}/sabnzbd/config/server/" ] ||
    { echo "sabnzbd/servers detail = ${sab_servers_detail:-missing}, want the server page"; fail=1; }
  # The namespace was box's first write, s5n-<login>: no flag named it.
  grep -qF "+ Namespace ${NS} (Pod Security restricted)" "$WORK/bootstrap1.txt" ||
    { echo "the plan did not show the namespace it creates"; fail=1; }
  [ "$(sed -n 's/^namespace: *//p' "$WORK/grant.yaml")" = "$NS" ] ||
    { echo "the grant's namespace is not ${NS} (s5n-<login>):"; grep -n '^namespace:' "$WORK/grant.yaml"; fail=1; }
  echo "  the grant's namespace is ${NS}, which no flag named"

  # ---- root's config, and the timer that makes updates happen ---------------
  # bootstrap writes root's box.yaml once, beside the cluster record (the same
  # rule --record follows: move the record and the file moves with it), and
  # never again: the comments are its documentation and the answers below them
  # are root's. The mode is the notice address's, which can carry a token.
  conf="$WORK/box.yaml"
  [ -f "$conf" ] || { echo "bootstrap wrote no box.yaml beside the record"; fail=1; }
  cat >"$WORK/box.yaml.expected" <<'EOF'
# box's settings for this host. box never rewrites this file; edit it by hand.
update:
  timer: on        # off: no update checks and no health notices
  interval: 1h     # how often the timer checks for a newer release; 15m at least
  hold-box: false  # true: take no new box, the same as --hold-box on every run
  playback-hold: 24h  # longest wait while someone is playing; off or 0s turns it off
notices:
  url: ""          # box POSTs a JSON notice here after updates and on health changes
EOF
  cmp -s "$WORK/box.yaml.expected" "$conf" ||
    { echo "box.yaml is not the file bootstrap writes:"; diff "$WORK/box.yaml.expected" "$conf" | head -5; fail=1; }
  conf_mode=$(stat -c '%a' "$conf" 2>/dev/null || true)
  [ "$conf_mode" = 600 ] ||
    { echo "box.yaml is mode ${conf_mode}, want 600: the notice address can carry a token"; fail=1; }
  conf_sha=$(sha256sum "$conf" | cut -d' ' -f1)

  # The timer is two files box wrote here because this run named a directory: the
  # service runs this binary for the three paths this run installed, and has no
  # timeout, because an update waits out an app's startup budget.
  units="$WORK/units"
  for unit in box-update.service box-update.timer; do
    [ -f "$units/$unit" ] || { echo "bootstrap wrote no ${unit}"; fail=1; continue; }
    unit_mode=$(stat -c '%a' "$units/$unit" 2>/dev/null || true)
    [ "$unit_mode" = 644 ] ||
      { echo "${unit} is mode ${unit_mode}, want 644: systemd reads it, not root alone"; fail=1; }
  done
  exec_start=$(sed -n 's/^ExecStart=//p' "$units/box-update.service" 2>/dev/null | sed 's/[[:space:]]*$//' || true)
  echo "  ExecStart: ${exec_start}"
  [ "$exec_start" = "${WORK}/box update --timer --record ${WORK}/cluster.yaml --grant ${WORK}/grant.yaml --values ${WORK}/values.yaml" ] ||
    { echo "box-update.service does not run this box for the files this run installed"; fail=1; }
  grep -qxF "TimeoutStartSec=0" "$units/box-update.service" 2>/dev/null ||
    { echo "box-update.service has a start timeout: an update can wait out an app's startup budget"; fail=1; }
  # The timer only wakes box, which decides what a wake is worth.
  for line in OnBootSec=10min OnUnitActiveSec=15min RandomizedDelaySec=10min WantedBy=timers.target; do
    grep -qxF "$line" "$units/box-update.timer" 2>/dev/null ||
      { echo "box-update.timer has no ${line}:"; head -12 "$units/box-update.timer" 2>/dev/null; fail=1; }
  done
  # What a re-run must not touch: the bytes, and the mtime a rewrite would move.
  unit_state() {
    for unit in box-update.service box-update.timer; do
      printf '%s %s %s\n' "$unit" "$(sha256sum "$units/$unit" | cut -d' ' -f1)" "$(stat -c '%y' "$units/$unit")"
    done
  }
  # --unit-dir starts nothing: the systemd these are for is not this host's.
  if grep -q "systemctl" "$WORK/bootstrap1.txt"; then
    echo "--unit-dir ran systemctl: $(grep -m1 "systemctl" "$WORK/bootstrap1.txt")"; fail=1
  fi
  # The timer is a row in the guard's block: on, its interval, and the one edit off.
  if ! grep -qE "^✓ updates +on · checked every 1h$" "$WORK/bootstrap1.txt" ||
    ! grep -qF "set update.timer to off in box.yaml" "$WORK/bootstrap1.txt"; then
    echo "bootstrap did not say what it scheduled"; fail=1
  fi

  # MetalLB is a release, its pool the node's /32, the Gateway reports that address, and it answered.
  no_probe_service
  [ "$(helm_revision metallb-system)" != 0 ] || { echo "MetalLB is not a Helm release after the install"; fail=1; }
  # The release is box's because box labelled it, not because of its name.
  $HELM get metadata metallb -n metallb-system -o json |
    python3 -c 'import json,sys; d=json.load(sys.stdin); m=d["labels"].get("app.kubernetes.io/managed-by"); print("  metallb release managed-by:", m); sys.exit(0 if m=="box" else 1)' || fail=1
  node_ip=$($K get node -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
  pool_addr=$($K -n metallb-system get ipaddresspool s5n-pool -o jsonpath='{.spec.addresses[0]}')
  gw_addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}')
  gw_programmed=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.conditions[?(@.type=="Programmed")].status}')
  echo "  node ${node_ip}, MetalLB pool ${pool_addr}, Gateway ${gw_addr} (Programmed ${gw_programmed})"
  [ "$pool_addr" = "${node_ip}/32" ] || { echo "box's pool is ${pool_addr}, want ${node_ip}/32"; fail=1; }
  [ "$gw_addr" = "$node_ip" ] || { echo "the Gateway reports ${gw_addr}, want the pool's ${node_ip}"; fail=1; }
  [ "$gw_programmed" = True ] || { echo "the Gateway is not Programmed"; fail=1; }
  grep -qF "the Gateway answers on ${gw_addr}:80 (HTTP " "$bootstrap_log" ||
    { echo "box did not report the reachability check on ${gw_addr}"; fail=1; }
  grep -qE "^✓ Gateway address  ${gw_addr} · " "$WORK/bootstrap1.txt" ||
    { echo "the Gateway's row does not carry the address it answers on"; fail=1; }

  # ---- TLS: Pebble proved HTTP-01 through the Gateway ------------------------
  # cert-manager created an order, Pebble fetched the challenge on port 80 through the
  # Gateway, and the chain is signed by Pebble's CA. https with --cacert proves the
  # listener serves it; the redirect and the challenge path prove which route wins.
  cert=s5n-tls-box-example-test
  # The run's hosts are one row: their issuer, how many names, and why.
  grep -qE "^· certificates +Let's Encrypt for 5 hosts · tls\.issuer=letsencrypt forces Let's Encrypt$" "$WORK/bootstrap1.txt" ||
    { echo "configure did not say the issuer was forced:";
      grep -E "Let's Encrypt" "$WORK/bootstrap1.txt" | head -3; fail=1; }
  grep -qE "^  ✓ ${DOMAIN} +https \\(Let's Encrypt\\)" "$WORK/bootstrap1.txt" ||
    { echo "box did not serve the box's own host from Let's Encrypt:";
      grep -E "front door|${DOMAIN}" "$WORK/bootstrap1.txt" | tail -3; fail=1; }
  $K -n s5n-gateway wait --for=condition=Ready "certificate/$cert" --timeout=180s ||
    { echo "the Certificate never became Ready"; fail=1; }
  cert_issuer=$($K -n s5n-gateway get certificate "$cert" -o jsonpath='{.spec.issuerRef.name}')
  [ "$cert_issuer" = s5n-letsencrypt ] || { echo "the Certificate names issuer ${cert_issuer}"; fail=1; }
  acme_server=$($K get clusterissuer s5n-letsencrypt -o jsonpath='{.spec.acme.server}')
  [ "$acme_server" = "https://pebble.pebble.svc:14000/dir" ] ||
    { echo "s5n-letsencrypt points at ${acme_server}, not the test server"; fail=1; }
  # The test override accepts Pebble's self-signed endpoint.
  [ "$($K get clusterissuer s5n-letsencrypt -o jsonpath='{.spec.acme.skipTLSVerify}')" = true ] ||
    { echo "the test issuer does not accept Pebble's certificate"; fail=1; }

  # The listener references the Certificate's Secret, and the shared generic http
  # listener stays from All so hosts without a certificate keep serving. This host's
  # own port-80 listener is hostname-matched and narrowed to s5n-gateway, which
  # listener isolation prefers: that is what makes the redirect win over an app
  # route's longer prefix without closing port 80 for any other host.
  listener_port=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="https-box-example-test")].port}')
  listener_secret=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="https-box-example-test")].tls.certificateRefs[0].name}')
  listener_routes=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="https-box-example-test")].allowedRoutes.namespaces.from}')
  http_routes=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http")].allowedRoutes.namespaces.from}')
  http_host_port=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http-box-example-test")].port}')
  http_host_hostname=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http-box-example-test")].hostname}')
  http_host_routes=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http-box-example-test")].allowedRoutes.namespaces.from}')
  http_host_selector=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http-box-example-test")].allowedRoutes.namespaces.selector.matchLabels.kubernetes\.io/metadata\.name}')
  echo "  listener https-box-example-test: ${listener_port} -> ${listener_secret}, 443 routes ${listener_routes}"
  echo "  listener http-box-example-test: ${http_host_port} ${http_host_hostname}, 80 routes ${http_host_routes} (${http_host_selector}); generic http routes ${http_routes}"
  [ "$listener_port" = 443 ] || { echo "no HTTPS listener on 443"; fail=1; }
  [ "$listener_secret" = "$cert" ] || { echo "the listener does not reference ${cert}"; fail=1; }
  [ "$listener_routes" = All ] || { echo "the HTTPS listener does not admit the seedbox's routes"; fail=1; }
  [ "$http_routes" = All ] || { echo "the shared http listener was narrowed (from ${http_routes}): it must keep serving every host"; fail=1; }
  [ "$http_host_port" = 80 ] || { echo "the host's own port-80 listener is on ${http_host_port}"; fail=1; }
  [ "$http_host_hostname" = "$DOMAIN" ] || { echo "the host's port-80 listener matches ${http_host_hostname}, want ${DOMAIN}"; fail=1; }
  [ "$http_host_routes" = Selector ] || { echo "the host's port-80 listener was not narrowed to s5n-gateway"; fail=1; }
  [ "$http_host_selector" = s5n-gateway ] || { echo "the host's port-80 listener selects ${http_host_selector}, want s5n-gateway"; fail=1; }

  # The redirect attaches to the host's own port-80 listener. The chart's routes attach
  # with no sectionName, so under isolation they land on HTTPS and the generic http
  # listener -- never on the host's port-80 one.
  redirect_section=$($K -n s5n-gateway get httproute s5n-tls-box-example-test-redirect -o jsonpath='{.spec.parentRefs[0].sectionName}')
  echo "  redirect route sectionName: ${redirect_section}"
  [ "$redirect_section" = "http-box-example-test" ] || { echo "the redirect does not attach to http-box-example-test"; fail=1; }
  $K -n "$NS" get httproute -o json | python3 -c '
import json, sys
items = json.load(sys.stdin).get("items", [])
bad = []
for r in items:
    for ref in r["spec"]["parentRefs"]:
        if ref.get("sectionName"):
            bad.append(r["metadata"]["name"] + " -> " + ref["sectionName"])
if bad:
    print("app routes pin a listener: " + ", ".join(bad))
    sys.exit(1)
print("  app routes: %d HTTPRoutes, none pins a sectionName" % len(items))
' || { echo "the chart's app routes must attach without a sectionName"; fail=1; }

  https_code=$(https_get "$gw_addr" /sonarr/ping "$WORK/pebble-root.pem")
  echo "  HTTPS ${DOMAIN}/sonarr/ping through the Gateway: ${https_code}"
  [ "$https_code" = 200 ] || { echo "HTTPS did not answer 200 with Pebble's CA"; fail=1; }

  http_code=$(curl -sS -D "$WORK/http-headers" -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:80:${gw_addr}" "http://${DOMAIN}/sonarr/ping" || true)
  echo "  HTTP ${DOMAIN}/sonarr/ping: ${http_code}"
  [ "$http_code" = 301 ] || { echo "an app path on port 80 was not redirected"; fail=1; }
  grep -qi "^location: https://${DOMAIN}/sonarr/ping" "$WORK/http-headers" ||
    { echo "the redirect does not point at HTTPS"; fail=1; }

  # ---- the login: root's seedbox is behind Authelia --------------------------
  # The SecurityPolicy targets the Gateway itself, so every listener and route asks
  # Authelia first -- including the shared port-80 listener, which keeps an app from
  # being served unauthenticated over plain HTTP.
  log "the login: an unauthenticated app path redirects to the portal"
  authelia_pod=$($K -n s5n-system get pod -l app.kubernetes.io/name=authelia -o jsonpath='{.items[0].metadata.name}' || true)
  authelia_uid=$($K -n s5n-system get pod -l app.kubernetes.io/name=authelia -o jsonpath='{.items[0].metadata.uid}' || true)
  authelia_runas=$($K -n s5n-system get deploy authelia -o jsonpath='{.spec.template.spec.securityContext.runAsUser}' || true)
  authelia_image=$($K -n s5n-system get deploy authelia -o jsonpath='{.spec.template.spec.containers[0].image}' || true)
  policy_target=$($K -n s5n-gateway get securitypolicy s5n-authelia -o jsonpath='{.spec.targetRefs[0].kind}/{.spec.targetRefs[0].name}' || true)
  policy_accepted=$($K -n s5n-gateway get securitypolicy s5n-authelia -o jsonpath='{.status.ancestors[?(@.ancestorRef.name=="s5n")].conditions[?(@.type=="Accepted")].status}' || true)
  policy_failopen=$($K -n s5n-gateway get securitypolicy s5n-authelia -o jsonpath='{.spec.extAuth.failOpen}' || true)
  policy_headers=$($K -n s5n-gateway get securitypolicy s5n-authelia -o jsonpath='{.spec.extAuth.headersToExtAuth[*]}' || true)
  echo "  pod ${authelia_pod} (uid ${authelia_uid}), runAsUser ${authelia_runas}, image ${authelia_image}"
  echo "  SecurityPolicy -> ${policy_target}, Accepted ${policy_accepted}, failOpen ${policy_failopen}, headers [${policy_headers}]"
  [ -n "$authelia_pod" ] || { echo "the login has no pod"; fail=1; }
  [ "$authelia_runas" = 65532 ] || { echo "the login runs as ${authelia_runas}, want 65532"; fail=1; }
  # shellcheck disable=SC2153 # set by hack/e2e-box.sh before this file runs
  [ "$authelia_image" = "$AUTHELIA_IMAGE" ] ||
    { echo "the login runs ${authelia_image}, want the pinned ${AUTHELIA_IMAGE}"; fail=1; }
  [ "$policy_target" = Gateway/s5n ] ||
    { echo "the SecurityPolicy targets ${policy_target}, want the Gateway itself"; fail=1; }
  [ "$policy_accepted" = True ] || { echo "Envoy Gateway never accepted the SecurityPolicy"; fail=1; }
  [ "$policy_failopen" = false ] || { echo "the SecurityPolicy fails open"; fail=1; }
  case " ${policy_headers} " in
    *" cookie "*) ;;
    *) echo "headersToExtAuth = [${policy_headers}]: without cookie every request is anonymous"; fail=1 ;;
  esac
  # Accept and X-Requested-With are what Authelia answers a page's own call with (401
  # for a non-navigation, 302 for one): neither is an Envoy ext_authz default, so both
  # must be named.
  case " ${policy_headers} " in
    *" accept "*) ;;
    *) echo "headersToExtAuth = [${policy_headers}]: every request would be answered as a navigation, including a page's own XHR"; fail=1 ;;
  esac
  case " ${policy_headers} " in
    *" x-requested-with "*) ;;
    *) echo "headersToExtAuth = [${policy_headers}]: a client that marks its call as an XHR has the mark dropped before the login sees it"; fail=1 ;;
  esac
  # The endpoint asks for the session cookie and nothing else, so no header an app
  # sends can decide whether a signed-in person is let in -- the empty `Authorization:
  # Bearer ` from a page holding no token once answered 401 beside a valid session
  # (install/platform/authelia/configuration.yml.tmpl).
  authz_strategies=$($K -n s5n-system get cm s5n-authelia -o json 2>/dev/null |
    python3 -c 'import json, sys, yaml
data = (json.load(sys.stdin).get("data") or {}).get("configuration.yml", "")
conf = yaml.safe_load(data) or {}
endpoint = ((conf.get("server") or {}).get("endpoints") or {}).get("authz", {}).get("ext-authz") or {}
print(",".join(s.get("name", "?") for s in endpoint.get("authn_strategies") or []))' 2>/dev/null || true)
  echo "  ext-authz asks for: ${authz_strategies:-nothing}"
  [ "$authz_strategies" = CookieSession ] ||
    { echo "the login's ext-authz endpoint asks for ${authz_strategies:-no strategy at all}: a header an app sends could decide who is let in"; fail=1; }
  # The state on the host, owned by the login's uid, with the digest the portal accepts below.
  pv_phase=$($K get pv s5n-authelia -o jsonpath='{.status.phase}' || true)
  pvc_phase=$($K -n s5n-system get pvc s5n-authelia -o jsonpath='{.status.phase}' || true)
  pv_path=$($K get pv s5n-authelia -o jsonpath='{.spec.hostPath.path}' || true)
  echo "  s5n-authelia: ${pv_phase} -> ${pvc_phase} (path ${pv_path})"
  [ "$pv_phase" = Bound ] || fail=1
  [ "$pvc_phase" = Bound ] || fail=1
  [ "$pv_path" = /var/lib/s5n/authelia ] || { echo "the login's volume backs ${pv_path}"; fail=1; }
  node_owner=$(docker exec "${CLUSTER}-control-plane" stat -c '%u:%g' /var/lib/s5n/authelia 2>/dev/null || echo missing)
  node_mode=$(docker exec "${CLUSTER}-control-plane" stat -c '%a' /var/lib/s5n/authelia 2>/dev/null || echo missing)
  echo "  /var/lib/s5n/authelia: owner ${node_owner}, mode ${node_mode}"
  [ "$node_owner" = 65532:65532 ] || { echo "the login's directory is not owned by its uid"; fail=1; }
  [ "$node_mode" = 700 ] || { echo "the login's directory is mode ${node_mode}, want 700"; fail=1; }
  $K -n s5n-system get secret s5n-authelia -o jsonpath='{.data.storage-encryption-key}' >/dev/null 2>&1 ||
    { echo "the login's storage encryption key is not in s5n-authelia"; fail=1; }
  # box's own words: one login row, and the run log names what it waited on.
  grep -qE "^✓ login +Authelia · " "$WORK/bootstrap1.txt" ||
    { echo "box did not report the login as one row"; grep -i login "$WORK/bootstrap1.txt" | head -5; fail=1; }
  grep -qF "login ready: s5n-system/authelia, SecurityPolicy s5n-gateway/s5n-authelia accepted" "$bootstrap_log" ||
    { echo "box did not say it installed the login and accepted its SecurityPolicy"; fail=1; }
  grep -qF "login: ${LOGIN} at https://${DOMAIN}/auth/" "$WORK/bootstrap1.txt" ||
    { echo "the final card did not print the login"; fail=1; }
  if grep -qF "$AUTHELIA_PASSWORD" "$WORK/bootstrap1.txt"; then
    echo "box printed the password: it is read from --password-file, and the card must not repeat it"
    fail=1
  fi
  # The login is installed before the release, so its Done line comes first.
  login_line=$(grep -nE "^✓ login " "$WORK/bootstrap1.txt" | head -1 | cut -d: -f1)
  release_line=$(grep -nE "^✓ s5n [0-9]" "$WORK/bootstrap1.txt" | head -1 | cut -d: -f1)
  echo "  transcript: login at line ${login_line}, release at line ${release_line}"
  if [ -z "$login_line" ] || [ -z "$release_line" ]; then
    echo "the transcript does not show both the login and the release"
    fail=1
  elif [ "$login_line" -ge "$release_line" ]; then
    echo "the login was not installed before the release"
    fail=1
  fi

  JAR="$WORK/authelia-jar.txt"
  rm -f "$JAR"
  unauth_headers="$WORK/unauth-headers.txt"
  unauth_code=$(curl -sS -o /dev/null -D "$unauth_headers" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/" 2>"$WORK/unauth.err" || true)
  unauth_location=$(grep -i '^location:' "$unauth_headers" | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
  echo "  GET https://${DOMAIN}/sonarr/ without a cookie: ${unauth_code} -> ${unauth_location}"
  [ "$unauth_code" = 302 ] ||
    { echo "an unauthenticated app path answered ${unauth_code}, not a redirect to the login (sonarr was served open)"; fail=1; }
  case "$unauth_location" in
    "https://${DOMAIN}/auth/"*) ;;
    *) echo "the redirect does not point at the portal: ${unauth_location}"; fail=1 ;;
  esac
  case "$unauth_location" in
    *"rd="*) ;;
    *) echo "the redirect carries no rd=, so the portal cannot send the browser back"; fail=1 ;;
  esac

  # Every opt-in app is behind the same login, and none keeps one of its own.
  for app in qui autobrr maintainerr lidarr bazarr sabnzbd filebrowser navidrome; do
    app_headers="$WORK/unauth-${app}-headers.txt"
    app_code=$(curl -sS -o /dev/null -D "$app_headers" -w '%{http_code}' \
      --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${DOMAIN}/${app}/" 2>/dev/null || true)
    app_location=$(grep -i '^location:' "$app_headers" | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
    echo "  GET https://${DOMAIN}/${app}/ without a cookie: ${app_code} -> ${app_location}"
    [ "$app_code" = 302 ] ||
      { echo "an unauthenticated /${app}/ answered ${app_code}, not a redirect to the login"; fail=1; }
    case "$app_location" in
      "https://${DOMAIN}/auth/"*) ;;
      *) echo "the /${app}/ redirect does not point at the portal: ${app_location}"; fail=1 ;;
    esac
  done

  # qBittorrent has no bypass at the edge, its API included: what reaches the WebUI
  # unauthenticated is only Envoy forwarding an admitted request or a pod the release's
  # NetworkPolicy lets in.
  for path in /qbittorrent/ /qbittorrent/api/v2/app/version; do
    qb_headers="$WORK/unauth-qbittorrent-headers.txt"
    : >"$qb_headers"
    qb_code=$(curl -sS -o /dev/null -D "$qb_headers" -w '%{http_code}' \
      --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${DOMAIN}${path}" 2>/dev/null || true)
    qb_location=$(sed -n 's/^[Ll]ocation: *//p' "$qb_headers" | tr -d '\r' | head -1 || true)
    echo "  GET https://${DOMAIN}${path} without a cookie: ${qb_code} -> ${qb_location}"
    [ "$qb_code" = 302 ] ||
      { echo "an unauthenticated ${path} answered ${qb_code}: qBittorrent is reachable through the edge without a login"; fail=1; }
    case "$qb_location" in
      "https://${DOMAIN}/auth/"*) ;;
      *) echo "the ${path} redirect does not point at the portal: ${qb_location}"; fail=1 ;;
    esac
  done

  # Port 80: this host's own listener carries no login, so an app URL gets the 301 -- never the UI.
  nl_section=$($K -n s5n-gateway get securitypolicy s5n-no-login-box-example-test -o jsonpath='{.spec.targetRefs[0].sectionName}' || true)
  nl_action=$($K -n s5n-gateway get securitypolicy s5n-no-login-box-example-test -o jsonpath='{.spec.authorization.defaultAction}' || true)
  nl_extauth=$($K -n s5n-gateway get securitypolicy s5n-no-login-box-example-test -o jsonpath='{.spec.extAuth}' || true)
  nl_accepted=$($K -n s5n-gateway get securitypolicy s5n-no-login-box-example-test -o jsonpath='{.status.ancestors[?(@.ancestorRef.sectionName=="http-box-example-test")].conditions[?(@.type=="Accepted")].status}' || true)
  echo "  port-80 Allow policy: sectionName ${nl_section}, defaultAction ${nl_action}, extAuth [${nl_extauth}], Accepted ${nl_accepted}"
  [ "$nl_section" = http-box-example-test ] ||
    { echo "the port-80 Allow targets ${nl_section}, want this host's own listener"; fail=1; }
  [ "$nl_action" = Allow ] || { echo "the port-80 policy does not allow: ${nl_action}"; fail=1; }
  [ -z "$nl_extauth" ] || { echo "the port-80 policy still carries extAuth"; fail=1; }
  [ "$nl_accepted" = True ] || { echo "Envoy Gateway never accepted the port-80 Allow"; fail=1; }

  # The Gateway-wide policy stays Accepted, and its Overridden condition names this host's port 80.
  gw_overridden=$($K -n s5n-gateway get securitypolicy s5n-authelia -o jsonpath='{.status.ancestors[?(@.ancestorRef.name=="s5n")].conditions[?(@.type=="Overridden")].status}' || true)
  gw_override_msg=$($K -n s5n-gateway get securitypolicy s5n-authelia -o jsonpath='{.status.ancestors[?(@.ancestorRef.name=="s5n")].conditions[?(@.type=="Overridden")].message}' || true)
  echo "  the Gateway-wide login is overridden on: ${gw_override_msg}"
  [ "$gw_overridden" = True ] ||
    { echo "Envoy Gateway does not report the Gateway-wide login overridden, so the port-80 Allow is not taking effect"; fail=1; }
  case "$gw_override_msg" in
    *"s5n-gateway/s5n/http-box-example-test"*) ;;
    *) echo "the login is not overridden on s5n-gateway/s5n/http-box-example-test: ${gw_override_msg}"; fail=1 ;;
  esac
  case "$gw_override_msg" in
    *"https-box-example-test"*) echo "the login is overridden on an HTTPS listener too: ${gw_override_msg}"; fail=1 ;;
  esac
  http_unauth=$(curl -sS -o "$WORK/port80-body" -D "$WORK/port80-headers" -w '%{http_code}' \
    --resolve "${DOMAIN}:80:${gw_addr}" "http://${DOMAIN}/sonarr/" 2>/dev/null || true)
  http_unauth_location=$(grep -i '^location:' "$WORK/port80-headers" | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
  echo "  GET http://${DOMAIN}/sonarr/ (port 80) without a cookie: ${http_unauth} -> ${http_unauth_location}"
  [ "$http_unauth" = 301 ] ||
    { echo "port 80 answered ${http_unauth} for an app path: it must redirect to HTTPS, not ask for a login or serve Sonarr"; fail=1; }
  [ "$http_unauth_location" = "https://${DOMAIN}/sonarr/" ] ||
    { echo "port 80 redirected to ${http_unauth_location}"; fail=1; }
  if grep -qi '<title>Sonarr' "$WORK/port80-body"; then
    echo "port 80 served Sonarr's UI in plaintext"
    fail=1
  fi

  # The shared generic http listener keeps the login, so a host with no certificate is
  # not served and not redirected into someone else's name. It has no hostname, so any
  # Host this host's listener does not match lands on it; with no route at all the
  # router answers 404 -- ext_authz attaches per route, so there is nothing to guard.
  shared_code=$(curl -sS -o "$WORK/shared-body" -w '%{http_code}' \
    --resolve "other.example.test:80:${gw_addr}" "http://other.example.test/sonarr/" 2>/dev/null || true)
  echo "  GET http://other.example.test/sonarr/ (the shared listener, no certificate): ${shared_code}"
  case "$shared_code" in
    404) ;;
    *) echo "the shared port-80 listener answered ${shared_code} for a host with no route and no certificate: want the router's 404, not an app"; fail=1 ;;
  esac
  if grep -qi '<title>Sonarr' "$WORK/shared-body"; then
    echo "the shared listener served Sonarr to a host with no certificate"
    fail=1
  fi

  # The portal is the login page and its assets resolve under /auth/, its own path.
  portal_code=$(curl -sS -o "$WORK/portal.html" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/auth/" 2>"$WORK/portal.err" || true)
  echo "  GET https://${DOMAIN}/auth/: ${portal_code} ($(wc -c <"$WORK/portal.html" 2>/dev/null || echo 0) bytes)"
  [ "$portal_code" = 200 ] || { echo "the portal did not answer 200"; fail=1; }
  grep -q 'manifest.json' "$WORK/portal.html" || { echo "the portal is not Authelia's HTML"; fail=1; }
  asset_code=$(curl -sS -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/auth/manifest.json" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/auth/manifest.json: ${asset_code}"
  [ "$asset_code" = 200 ] || { echo "the portal's assets do not resolve under /auth/"; fail=1; }

  # The login carries box's stylesheet, the stylesheet answers, and Authelia still
  # declares the tokens it overrides. The first assert catches the filter going away
  # (the path would fall through to the SPA as text/html and the browser would refuse
  # the sheet); the last catches an Authelia upgrade renaming a token, which leaves a
  # perfect stylesheet doing nothing.
  grep -q 'href="/auth/s5n-login.css"' "$WORK/portal.html" ||
    { echo "the login page carries no s5n stylesheet (filter missing?)"; fail=1; }
  login_css_code=$(curl -sS -o "$WORK/login.css" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/auth/s5n-login.css" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/auth/s5n-login.css: ${login_css_code}"
  [ "$login_css_code" = 200 ] || { echo "the s5n stylesheet did not answer 200 (${login_css_code})"; fail=1; }
  grep -q -- '--primary: #3dd6b5' "$WORK/login.css" ||
    { echo "the s5n stylesheet does not carry the accent"; fail=1; }
  app_css=$(sed -n 's/.*href="[./]*\(static\/css\/[^"]*\)".*/\1/p' "$WORK/portal.html" | head -1)
  app_css_code=$(curl -sS -o "$WORK/authelia.css" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/auth/${app_css}" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/auth/${app_css:-no-style-link}: ${app_css_code}"
  grep -q -- '--primary:' "$WORK/authelia.css" ||
    { echo "Authelia no longer declares --primary: the palette tokens moved"; fail=1; }

  # The digest in the node's users database is the one this password hashes to.
  login_json=$(printf '{"username":"%s","password":"%s","targetURL":"https://%s/sonarr/"}' \
    "$LOGIN" "$AUTHELIA_PASSWORD" "$DOMAIN")
  ff_headers="$WORK/firstfactor-headers.txt"
  ff_code=$(curl -sS -o "$WORK/firstfactor.json" -D "$ff_headers" -w '%{http_code}' \
    -c "$JAR" -X POST "https://${DOMAIN}/auth/api/firstfactor" \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    -H 'Content-Type: application/json' --data "$login_json" 2>"$WORK/firstfactor.err" || true)
  echo "  POST /auth/api/firstfactor: ${ff_code}"
  [ "$ff_code" = 200 ] || { echo "the login did not accept the password (${ff_code})"; sed -n 1,3p "$WORK/firstfactor.json" || true; fail=1; }
  grep -qi 'set-cookie: authelia_session=' "$ff_headers" ||
    { echo "no authelia_session cookie was set"; fail=1; }

  # A wrong password is refused once: Authelia bans an address after a handful of failures.
  wrong_code=$(curl -sS -o /dev/null -w '%{http_code}' -X POST "https://${DOMAIN}/auth/api/firstfactor" \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    -H 'Content-Type: application/json' \
    --data "$(printf '{"username":"%s","password":"not-the-password","targetURL":"https://%s/sonarr/"}' "$LOGIN" "$DOMAIN")" \
    2>/dev/null || true)
  echo "  POST /auth/api/firstfactor with a wrong password: ${wrong_code}"
  [ "$wrong_code" = 401 ] || { echo "a wrong password answered ${wrong_code}, want 401 from the portal"; fail=1; }

  # With the jar: the app itself, and the two prefixes that carry their own credentials.
  authed_code=$(curl -sS -o "$WORK/sonarr-authed.html" -w '%{http_code}' \
    -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/sonarr/ with the session: ${authed_code}"
  [ "$authed_code" = 200 ] || { echo "the login did not give access to Sonarr (${authed_code})"; fail=1; }
  grep -qi '<title>Sonarr' "$WORK/sonarr-authed.html" ||
    { echo "the 200 was not Sonarr's page: the cookie may not be in scope"; fail=1; }
  api_code=$(curl -sS -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/api/v3/system/status" 2>/dev/null || true)
  ping_code=$(curl -sS -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/ping" 2>/dev/null || true)
  echo "  without a cookie: /sonarr/api/v3/system/status ${api_code}, /sonarr/ping ${ping_code}"
  [ "$api_code" = 401 ] ||
    { echo "the API without a key answered ${api_code}: it must be Sonarr's own 401, not the login's redirect (the API bypass is missing)"; fail=1; }
  [ "$ping_code" = 200 ] || { echo "/sonarr/ping answered ${ping_code}: the ping bypass is missing"; fail=1; }

  # qBittorrent's API answers with no qBittorrent login: the edge's session is the only credential.
  qb_version=$(curl -sS -o "$WORK/qbittorrent-version.txt" -w '%{http_code}' \
    -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/qbittorrent/api/v2/app/version" 2>/dev/null || true)
  echo "  with the session: /qbittorrent/api/v2/app/version ${qb_version} ($(cat "$WORK/qbittorrent-version.txt" 2>/dev/null || true))"
  [ "$qb_version" = 200 ] ||
    { echo "qBittorrent's API answered ${qb_version} through the edge with a session: it is asking for a second login"; fail=1; }
  case "$(cat "$WORK/qbittorrent-version.txt" 2>/dev/null || true)" in
    v5.*) ;;
    *) echo "the 200 from qBittorrent's API is not its version string: the WebUI answered a login form instead"; fail=1 ;;
  esac

  # The WebUI's login is skipped for the Gateway's private address, so the edge's cookie
  # is the only gate in front of its API -- and that cookie is on the whole domain. What
  # tells a page on another host of this box from the UI's own writes is qBittorrent's
  # CSRF check, and a write it refuses must leave the setting alone.
  qb_prefs() {
    curl -sS -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${DOMAIN}/qbittorrent/api/v2/app/preferences" 2>/dev/null |
      python3 -c 'import json,sys; print(json.load(sys.stdin).get("save_path"))' 2>/dev/null || true
  }
  qb_set_path() { # qb_set_path <origin|-> <save path>: the status of a preference write
    local args=()
    [ "$1" != - ] && args=(-H "Origin: $1")
    curl -sS -o /dev/null -w '%{http_code}' -b "$JAR" "${args[@]}" \
      --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      --data-urlencode "json={\"save_path\":\"$2\"}" \
      "https://${DOMAIN}/qbittorrent/api/v2/app/setPreferences" 2>/dev/null || true
  }
  csrf_code=$(qb_set_path "https://${SEERR_HOST}" /data/downloads/csrf-should-not-apply)
  echo "  POST /qbittorrent/api/v2/app/setPreferences, Origin ${SEERR_HOST}: ${csrf_code}"
  case "$csrf_code" in
    401 | 403) : ;;
    *) echo "a POST from another host's page answered ${csrf_code}: qBittorrent's CSRF check is off, and the edge's cookie is all its API has"; fail=1 ;;
  esac
  csrf_saved=$(qb_prefs)
  [ "$csrf_saved" = /data/downloads ] ||
    { echo "the refused cross-origin write applied anyway: qBittorrent's save path is ${csrf_saved:-unreadable}"; fail=1; }
  own_code=$(qb_set_path "https://${DOMAIN}" /data/downloads)
  echo "  POST the same, Origin ${DOMAIN} (the UI's own): ${own_code}"
  [ "$own_code" = 200 ] ||
    { echo "the UI's own Origin answered ${own_code}: a browser's own writes are refused, so the Origin and the Host qBittorrent compares it with disagree"; fail=1; }
  job_code=$(qb_set_path - /data/downloads)
  echo "  POST the same, no Origin at all (the Job's shape): ${job_code}"
  [ "$job_code" = 200 ] ||
    { echo "a request carrying no Origin answered ${job_code}: the wiring Job, the Arrs and qui POST like this"; fail=1; }

  # Bazarr serves itself under the prefix its init container sealed into
  # general.base_url, so its page must be its own behind the session and its API accept
  # the key that container minted.
  bazarr_code=$(curl -sS -o "$WORK/bazarr-authed.html" -w '%{http_code}' \
    -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/bazarr/" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/bazarr/ with the session: ${bazarr_code}"
  [ "$bazarr_code" = 200 ] || { echo "the login did not give access to Bazarr (${bazarr_code})"; fail=1; }
  grep -qi '<base href="/bazarr/"' "$WORK/bazarr-authed.html" ||
    { echo "the 200 was not Bazarr's page under its prefix: the base URL was not sealed"; fail=1; }
  bazarr_key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.bazarr-apikey}' | base64 -d)
  bazarr_settings=$(curl -sS -w '\n%{http_code}' -b "$JAR" \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    -H "X-API-KEY: ${bazarr_key}" "https://${DOMAIN}/bazarr/api/system/settings" 2>/dev/null || true)
  bazarr_code=${bazarr_settings##*$'\n'}; bazarr_body=${bazarr_settings%$'\n'*}
  echo "  GET /bazarr/api/system/settings with its key: ${bazarr_code}"
  [ "$bazarr_code" = 200 ] ||
    { echo "Bazarr refused the API key the init container sealed into its config.yaml (${bazarr_code})"; fail=1; }
  pair=$(printf '%s' "$bazarr_body" | python3 -c 'import json,sys
d=json.load(sys.stdin)
print(d["sonarr"]["ip"], d["radarr"]["ip"], d["general"]["use_sonarr"], d["general"]["use_radarr"])' 2>/dev/null || true)
  echo "  /bazarr reads its pair: ${pair}"
  [ "$pair" = "sonarr radarr True True" ] ||
    { echo "Bazarr is not pointed at this release's own Sonarr and Radarr: ${pair}"; fail=1; }

  # SABnzbd's page behind the session and its API with the sealed key. The 200s prove
  # both 403 switches: the Host is in the image's own whitelist, and the route strips the
  # X-Forwarded-For and Forwarded headers SABnzbd refuses. Its root answers a 303
  # to its wizard until a news server is configured, so the check follows it.
  sab_code=$(curl -sSL -o "$WORK/sabnzbd-authed.html" -w '%{http_code}' \
    -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sabnzbd/" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/sabnzbd/ with the session: ${sab_code}"
  [ "$sab_code" = 200 ] || { echo "the login did not give access to SABnzbd (${sab_code})"; fail=1; }
  grep -qi '<html' "$WORK/sabnzbd-authed.html" ||
    { echo "the 200 was not SABnzbd's page"; fail=1; }
  sab_key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.sabnzbd-apikey}' | base64 -d)
  sab_version=$(curl -sS -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sabnzbd/api?mode=version&output=json" 2>/dev/null || true)
  sab_cats=$(curl -sS -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sabnzbd/api?mode=get_config&section=categories&output=json&apikey=${sab_key}" 2>/dev/null || true)
  sab_misc=$(curl -sS -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sabnzbd/api?mode=get_config&section=misc&keyword=complete_dir&output=json&apikey=${sab_key}" 2>/dev/null || true)
  printf '%s' "$sab_version" >"$WORK/sabnzbd-version.json"
  printf '%s' "$sab_cats" >"$WORK/sabnzbd-categories.json"
  printf '%s' "$sab_misc" >"$WORK/sabnzbd-misc.json"
  python3 - "$WORK/sabnzbd-version.json" "$WORK/sabnzbd-categories.json" "$WORK/sabnzbd-misc.json" <<'PY' || fail=1
import json, sys
version = json.load(open(sys.argv[1], encoding="utf-8"))
complete = json.load(open(sys.argv[3], encoding="utf-8"))["config"]["misc"]["complete_dir"]
cats = {c["name"]: c["dir"] for c in json.load(open(sys.argv[2], encoding="utf-8"))["config"]["categories"]}
problems = []
if not version.get("version"):
    problems.append(f"mode=version answered {version!r}")
if complete.rstrip("/") != "/data/downloads":
    problems.append(f"complete_dir = {complete!r}, want the data claim")
for name, direction in {"tv": "tv", "movies": "movies", "music": "music"}.items():
    if cats.get(name) != direction:
        problems.append(f"{name}: dir {cats.get(name)!r}, want {direction!r}")
if problems:
    print("SABnzbd: " + "; ".join(problems))
    sys.exit(1)
print(f"  SABnzbd {version['version']}: {complete}, categories {sorted(cats)}")
PY


  # ---- the login is reachable only through the Gateway ----------------------
  # Authelia believes X-Forwarded-Proto and -Host, so a pod calling 9091 directly could
  # answer for any host -- the measured hole when s5n-system had no NetworkPolicy. The
  # probe carries no release label, so it proves the login's ingress policy.
  log "the login refuses every caller but the Gateway"
  # A bare `kubectl run` is refused by Pod Security, and that refusal must not read as the timeout.
  # The pod runs as the seedbox's own user, the only one the grant's binding admits.
  # shellcheck disable=SC2086 # $K is kubectl and its context, two words
  probe_out=$(timeout 90 $K -n "$NS" run oidc-probe --rm -i --restart=Never \
    --labels=s5n.io/probe=oidc --image="$CURL_IMAGE" --quiet \
    --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":'"$SEEDBOX_PUID"',"runAsGroup":'"$SEEDBOX_PGID"',"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"oidc-probe","image":"'"$CURL_IMAGE"'","command":["curl","-s","-o","/dev/null","--max-time","5","-w","%{http_code}","http://authelia.s5n-system:9091/auth/api/health"],"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"runAsNonRoot":true,"runAsUser":'"$SEEDBOX_PUID"'}}]}}' \
    2>&1 || true)
  echo "  probe (no release label) -> authelia.s5n-system:9091/auth/api/health: ${probe_out:-timed out}"
  case "$probe_out" in
    *000*) : ;;
    200* | *200*) echo "the login answered a pod directly: its ingress policy is missing or admits the wrong peer"; fail=1 ;;
    "") echo "the probe produced no answer at all, so it proves nothing"; fail=1 ;;
    *Forbidden* | *violates* | *Invalid*)
      echo "the probe pod was refused before it ran, so the login was never asked: ${probe_out}"; fail=1 ;;
    *) echo "the probe answered ${probe_out}, which is not a timeout"; fail=1 ;;
  esac
  # And the proxy is still admitted: the cookie-jar block above logged in this run.
  $K -n "$NS" delete pod oidc-probe --ignore-not-found >/dev/null 2>&1 || true

  # ---- the apps with a host of their own ------------------------------------
  # Seerr and Plex at seerr.<domain> and plex.<domain>: their own Pebble certificate,
  # their own listeners and a route by Host.
  log "the app hosts: a certificate and a listener each, and Seerr on its own name"
  for app_host in "plex:${PLEX_HOST}" "seerr:${SEERR_HOST}" "pbh:${PBH_HOST}" "jellyfin:${JELLYFIN_HOST}"; do
    app=${app_host%%:*}; host=${app_host##*:}
    label=${host//./-}
    cert=s5n-tls-${label}
    grep -qE "^  ✓ ${host} +https \\(Let's Encrypt\\)" "$WORK/bootstrap1.txt" ||
      { echo "box did not serve ${host} from Let's Encrypt"; fail=1; }
    $K -n s5n-gateway wait --for=condition=Ready "certificate/$cert" --timeout=180s ||
      { echo "the ${app} host's Certificate never became Ready"; fail=1; }
    got_issuer=$($K -n s5n-gateway get certificate "$cert" -o jsonpath='{.spec.issuerRef.name}' || true)
    [ "$got_issuer" = s5n-letsencrypt ] || { echo "${cert} names issuer ${got_issuer}"; fail=1; }
    got_secret=$($K -n s5n-gateway get gateway s5n \
      -o jsonpath="{.spec.listeners[?(@.name==\"https-${label}\")].tls.certificateRefs[0].name}" || true)
    got_http=$($K -n s5n-gateway get gateway s5n \
      -o jsonpath="{.spec.listeners[?(@.name==\"http-${label}\")].hostname}" || true)
    echo "  ${host}: certificate ${cert}, https listener -> ${got_secret}, http listener on ${got_http}"
    [ "$got_secret" = "$cert" ] || { echo "the ${app} host's HTTPS listener references ${got_secret}"; fail=1; }
    [ "$got_http" = "$host" ] || { echo "the ${app} host's port-80 listener matches ${got_http}"; fail=1; }
  done

  # Seerr's page on its own name. It has a bypass -- it signs users in through Plex --
  # so no cookie means Seerr's own login, not Authelia's portal, and the portal's cookie
  # (whose domain covers the subdomain) still gets the same page.
  seerr_unauth=$WORK/seerr-unauth.html
  # Its root is a redirect of its own, fetched the way a browser gets it.
  seerr_code=$(curl -sS -L -o "$seerr_unauth" -w '%{http_code}' \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  GET https://${SEERR_HOST}/ without a session (following Seerr's redirect): ${seerr_code}"
  [ "$seerr_code" = 200 ] || { echo "Seerr's own host answered ${seerr_code}"; fail=1; }
  grep -qi '<!doctype html' "$seerr_unauth" || { echo "Seerr's host did not serve an HTML page"; fail=1; }
  seerr_asset=$(grep -oE '(src|href)="/[^"]+\.(js|css)"' "$seerr_unauth" | head -1 | sed 's/^[a-z]*="//; s/"$//' || true)
  echo "  asset the page references: ${seerr_asset}"
  case "$seerr_asset" in
    "/"*) ;;
    "") echo "Seerr's page referenced no script or stylesheet"; fail=1 ;;
    *) echo "the asset ${seerr_asset} is not absolute: Seerr is not served from its own root"; fail=1 ;;
  esac
  if [ -n "$seerr_asset" ]; then
    asset_code=$(curl -sS -o /dev/null -w '%{http_code}' \
      --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${SEERR_HOST}${seerr_asset}" 2>/dev/null || true)
    echo "  GET https://${SEERR_HOST}${seerr_asset}: ${asset_code}"
    [ "$asset_code" = 200 ] || { echo "Seerr's asset does not resolve on its own host"; fail=1; }
  fi
  seerr_authed=$(curl -sS -L -o "$WORK/seerr-authed.html" -w '%{http_code}' -b "$JAR" \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  GET https://${SEERR_HOST}/ with the portal's session cookie: ${seerr_authed}"
  [ "$seerr_authed" = 200 ] || { echo "Seerr's own host answered ${seerr_authed} with a session cookie"; fail=1; }
  # Authelia's cookie is named for the box, which a browser sends to a subdomain too.
  cookie_domain=$($K -n s5n-system get cm s5n-authelia -o jsonpath='{.data.configuration\.yml}' |
    python3 -c 'import sys, re; print(re.search(r"- domain: \x27([^\x27]+)\x27", sys.stdin.read()).group(1))' 2>/dev/null || true)
  echo "  the login's session cookie domain: ${cookie_domain}"
  [ "$cookie_domain" = "$DOMAIN" ] || { echo "the cookie domain is ${cookie_domain}, want ${DOMAIN} (it covers its subdomains)"; fail=1; }
  # ---- PeerBanHelper: one login, and its API behind it -----------------------
  # The chart switches PBH's own WebUI login off: its page sends /api/... with a token
  # only the browser could hold. So the edge's login is the only one, measured here:
  # without the portal's cookie the page redirects, and with it the API answers.
  pbh_headers="$WORK/pbh-unauth-headers.txt"
  : >"$pbh_headers"
  pbh_unauth=$(curl -sS -o /dev/null -D "$pbh_headers" -w '%{http_code}' \
    --resolve "${PBH_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${PBH_HOST}/" 2>/dev/null || true)
  pbh_location=$(sed -n 's/^[Ll]ocation: *//p' "$pbh_headers" | tr -d '\r' | head -1)
  echo "  GET https://${PBH_HOST}/ without a session: ${pbh_unauth} -> ${pbh_location}"
  [ "$pbh_unauth" = 302 ] ||
    { echo "PBH's own host answered ${pbh_unauth} without a session: the app is served open"; fail=1; }
  case "$pbh_location" in
    "https://${DOMAIN}/auth/"*) ;;
    *) echo "PBH's redirect does not point at the portal: ${pbh_location}"; fail=1 ;;
  esac
  pbh_api=$(curl -sS -o "$WORK/pbh-downloaders.json" -w '%{http_code}' -b "$JAR" \
    --resolve "${PBH_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${PBH_HOST}/api/downloaders" 2>/dev/null || true)
  echo "  GET https://${PBH_HOST}/api/downloaders with the portal's session: ${pbh_api}"
  [ "$pbh_api" = 200 ] ||
    { echo "PBH answered the app's own API with ${pbh_api}: it is asking for a second login"; fail=1; }
  # A browser that has been there sends PBH's own token as `Authorization: Bearer ...`.
  # The same call with a token this box never issued, beside the portal's session, is the
  # app's answer -- not a redirect and not a 401: a header of the app's own must never
  # lock a signed-in person out.
  pbh_stale=$(curl -sS -o "$WORK/pbh-stale.json" -w '%{http_code}' -b "$JAR" \
    -H 'Authorization: Bearer stale-token-from-a-browser' \
    --resolve "${PBH_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${PBH_HOST}/api/downloaders" 2>/dev/null || true)
  echo "  GET https://${PBH_HOST}/api/downloaders with the session and a stale Bearer: ${pbh_stale}"
  [ "$pbh_stale" = 200 ] ||
    { echo "PBH answered a signed-in request carrying its own stale token with ${pbh_stale}: the edge is reading the header instead of the session"; fail=1; }
  python3 - "$WORK/pbh-stale.json" <<'PYSTALE' || fail=1
import json, sys
try:
    rows = json.load(open(sys.argv[1], encoding="utf-8"))["data"]
except Exception as exc:
    print("  the 200 is not PBH's downloader list: %s" % exc)
    sys.exit(1)
if len(rows) != 1 or rows[0].get("id") != "qbittorrent":
    print("  the 200 is not PBH's answer: %r" % (rows,))
    sys.exit(1)
PYSTALE
  # Its page posts an empty token on load, and a 200 is the token dialog not appearing.
  pbh_login=$(curl -sS -o "$WORK/pbh-login.json" -w '%{http_code}' -b "$JAR" \
    -X POST -H 'Content-Type: application/json' -d '{"token":""}' \
    --resolve "${PBH_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${PBH_HOST}/api/auth/login" 2>/dev/null || true)
  echo "  POST https://${PBH_HOST}/api/auth/login with the portal's session: ${pbh_login} $(head -c 120 "$WORK/pbh-login.json" 2>/dev/null || true)"
  [ "$pbh_login" = 200 ] ||
    { echo "PBH answered the page's first call with ${pbh_login}: a browser shows its token dialog"; fail=1; }
  grep -qi "Skipping WebUI login" "$WORK/pbh-login.json" ||
    { echo "PBH's login answered 200 without saying the switch skipped it, so it may be a different 200: $(head -c 200 "$WORK/pbh-login.json")"; fail=1; }
  pbh_id=$(python3 -c 'import json,sys
rows = json.load(open(sys.argv[1], encoding="utf-8"))["data"]
print(rows[0]["id"] if len(rows) == 1 else "")' "$WORK/pbh-downloaders.json" 2>/dev/null || true)
  echo "  PBH holds one downloader: ${pbh_id}"
  [ "$pbh_id" = qbittorrent ] || { echo "PBH holds ${pbh_id}, want the one downloader the Job registers"; fail=1; }
  # Its config carries no credential either: HEALTHY is PBH's verdict that it polls qBittorrent.
  pbh_status=$(curl -sS -o "$WORK/pbh-status.json" -w '%{http_code}' -b "$JAR" \
    --resolve "${PBH_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${PBH_HOST}/api/downloaders/qbittorrent/status" 2>/dev/null || true)
  echo "  GET https://${PBH_HOST}/api/downloaders/qbittorrent/status: ${pbh_status}"
  [ "$pbh_status" = 200 ] || { echo "PBH did not answer its own status endpoint (${pbh_status})"; fail=1; }
  python3 - "$WORK/pbh-status.json" <<'PYPBH' || fail=1
import json, sys
status = json.load(open(sys.argv[1], encoding="utf-8"))["data"]
cfg = status.get("config") or {}
print("  PBH's downloader: %s, username %r, password %d characters"
      % (status.get("lastStatus"), cfg.get("username"), len(cfg.get("password") or "")))
ok = True
if status.get("lastStatus") != "HEALTHY":
    print("  PBH is not healthy on qBittorrent: %s" % status.get("lastStatusMessage"))
    ok = False
if cfg.get("username") or cfg.get("password"):
    print("  PBH holds a qBittorrent credential: HEALTHY proves it needs none")
    ok = False
sys.exit(0 if ok else 1)
PYPBH

  # The old path is gone: no route matches it. Its status code cannot say so, because the
  # dashboard's page takes what no app's route claims, so /seerr/ reaches the login like
  # any other path of the page.
  $K -n "$NS" get httproute -o json | python3 -c '
import json, sys
left = []
for r in json.load(sys.stdin).get("items", []):
    for rule in r["spec"].get("rules") or []:
        for m in rule.get("matches") or []:
            v = (m.get("path") or {}).get("value", "")
            if v == "/seerr" or v.startswith("/seerr/"):
                left.append("%s %s" % (r["metadata"]["name"], v))
if left:
    print("/seerr still has a path route: " + ", ".join(left))
    sys.exit(1)
print("  the old path /seerr: no HTTPRoute matches it")
' || { echo "a /seerr path route was left behind"; fail=1; }
  # The card says nothing about missing records: every name answered here.
  if grep -qE "add a DNS record for" "$WORK/bootstrap1.txt"; then
    echo "configure printed the no-DNS card row on a host whose names all resolve"
    fail=1
  fi

  # Path normalisation: Envoy normalises before its filters run (normalize_path is on
  # by default), so /sonarr/api/../ is a request for / -- not the API and not a bypass.
  # %2e%2e is not a separator and stays on the wire. Both are asserted against the UI.
  dotdot_code=$(curl -sS --path-as-is -o "$WORK/dotdot.html" -D "$WORK/dotdot-headers" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/api/../" 2>/dev/null || true)
  escaped_code=$(curl -sS --path-as-is -o "$WORK/escaped.html" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/api/%2e%2e/" 2>/dev/null || true)
  echo "  --path-as-is /sonarr/api/../: ${dotdot_code}; /sonarr/api/%2e%2e/: ${escaped_code}"
  [ "$dotdot_code" = 302 ] ||
    { echo "/sonarr/api/../ answered ${dotdot_code}: Envoy did not normalise it to /, so the login did not run"; fail=1; }
  if grep -qi '<title>Sonarr' "$WORK/dotdot.html"; then
    echo "/sonarr/api/../ served Sonarr's UI"
    fail=1
  fi
  if [ "$escaped_code" = 200 ] && grep -qi '<title>Sonarr' "$WORK/escaped.html"; then
    echo "/sonarr/api/%2e%2e/ served Sonarr's UI through the API bypass"
    fail=1
  fi

  # The challenge path is not asserted here: the renewal below observes the solver route.

  # ---- Jellyfin: its own accounts and a closed first-run window -------------
  # The chart's startup-wizard init container completes the wizard inside the pod, on
  # localhost, before the app starts. box makes the password, the chart keeps it in the
  # release Secret and box shows it once -- the line below is that once.
  log "Jellyfin: the person's account, the Job's account, and no window in front"
  jf_user_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.jellyfin-user-password}' | base64 -d || true)
  jf_box_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.jellyfin-box-password}' | base64 -d || true)
  [ -n "$jf_user_pw" ] || { echo "the release Secret has no jellyfin-user-password"; fail=1; }
  [ -n "$jf_box_pw" ] || { echo "the release Secret has no jellyfin-box-password"; fail=1; }
  app_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.app-password}' | base64 -d || true)
  [ -n "$app_pw" ] && [ "$jf_user_pw" = "$app_pw" ] ||
    { echo "Jellyfin's account was not given the app password"; fail=1; }
  grep -qE "^app password: ${app_pw}  \(shown once, for .*Jellyfin.* as ${LOGIN}\)$" "$WORK/bootstrap1.txt" ||
    { echo "configure did not show the app password once with Jellyfin and the account it opens (${LOGIN})"; fail=1; }

  # The init container's record: it succeeded, it bound to loopback, the app never had the password.
  jf_init_exit=$($K -n "$NS" get pod jellyfin-0 -o jsonpath='{.status.initContainerStatuses[?(@.name=="startup-wizard")].state.terminated.exitCode}' || true)
  echo "  startup-wizard init container exit: ${jf_init_exit}"
  [ "$jf_init_exit" = 0 ] || { echo "the wizard's init container did not succeed (${jf_init_exit})"; fail=1; }
  jf_init_log=$($K -n "$NS" logs jellyfin-0 -c startup-wizard 2>/dev/null || true)
  grep -q 'startup wizard: complete' <<<"$jf_init_log" ||
    { echo "the init container has no 'startup wizard: complete' line"; fail=1; }
  grep -q 'Kestrel is listening on 127.0.0.1' <<<"$jf_init_log" ||
    { echo "the init container's server did not bind loopback"; fail=1; }
  jf_main_mounts=$($K -n "$NS" get pod jellyfin-0 -o jsonpath='{range .spec.containers[?(@.name=="jellyfin")]}{range .volumeMounts[*]}{.name}{"\n"}{end}{end}' || true)
  if grep -qxF keys <<<"$jf_main_mounts"; then
    echo "the app container mounts the person's Jellyfin password"
    fail=1
  fi

  jf_code=$(curl -sS -o "$WORK/jf-info.json" -w '%{http_code}' \
    --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${JELLYFIN_HOST}/System/Info/Public" 2>/dev/null || true)
  echo "  GET https://${JELLYFIN_HOST}/System/Info/Public: ${jf_code}"
  [ "$jf_code" = 200 ] || fail=1
  grep -q '"StartupWizardCompleted":true' "$WORK/jf-info.json" ||
    { echo "Jellyfin reports the wizard incomplete: the init container did not finish it"; fail=1; }
  jf_ui=$(curl -sS -L -o "$WORK/jellyfin.html" -w '%{http_code}' \
    --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${JELLYFIN_HOST}/" 2>/dev/null || true)
  echo "  GET https://${JELLYFIN_HOST}/: ${jf_ui}"
  if [ "$jf_ui" != 200 ] || ! grep -qi '<!doctype html' "$WORK/jellyfin.html"; then
    echo "Jellyfin's own host did not serve its UI: ${jf_ui}"; fail=1
  fi

  # jf_token <user> <password>: a session token, empty when refused.
  jf_token() {
    curl -sS --max-time 30 --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      -H 'Content-Type: application/json' -d "{\"Username\":\"$1\",\"Pw\":\"$2\"}" \
      -H "Authorization: MediaBrowser Client=\"s5n\", Device=\"e2e\", DeviceId=\"e2e\", Version=\"1.0\"" \
      "https://${JELLYFIN_HOST}/Users/AuthenticateByName" 2>/dev/null |
      python3 -c 'import json,sys
try: print(json.load(sys.stdin).get("AccessToken") or "")
except Exception: print("")' || true
  }
  jf_user_token=$(jf_token "$LOGIN" "$jf_user_pw")
  [ -n "$jf_user_token" ] ||
    { echo "${LOGIN} cannot sign in with the password box showed"; fail=1; }
  jf_box_token=$(jf_token s5n "$jf_box_pw")
  [ -n "$jf_box_token" ] || { echo "the Job's own Jellyfin account cannot sign in"; fail=1; }
  jf_api() {
    local token=$1; shift
    curl -sS --max-time 30 --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      -H "Authorization: MediaBrowser Client=\"s5n\", Device=\"e2e\", DeviceId=\"e2e\", Version=\"1.0\", Token=\"${token}\"" "$@"
  }
  # The libraries the Job created, from the receipt it published.
  jf_status=$($K -n "$NS" get configmap s5n-wiring -o jsonpath='{.data.status\.json}' 2>/dev/null || true)
  echo "$jf_status" >"$WORK/jf-status.json"
  # A receipt read that cannot parse is a failed scenario, never a silent pass.
  python3 - "$WORK/jf-status.json" <<'PYLIBS' || { echo "the receipt's Jellyfin library rows could not be read"; fail=1; }
import json, sys
try:
    steps = json.load(open(sys.argv[1])).get("steps") or []
except Exception as exc:
    print("  the Job published no receipt to read: %s" % exc)
    sys.exit(1)
byName = {s.get("name"): s for s in steps}
missing = [n for n in ("sonarr", "radarr", "lidarr") if byName.get("jellyfin/library/" + n, {}).get("result") != "ok"]
if missing:
    print("  the receipt has no ok row for %s: the Job built no library for them" % ", ".join(missing))
    sys.exit(1)
PYLIBS
  # The administrator's endpoint answers through the Gateway, and the box's key lists the same.
  jf_libs_code=$(jf_api "$jf_user_token" -o "$WORK/jf-libs.json" -w '%{http_code}' \
    "https://${JELLYFIN_HOST}/Library/VirtualFolders" || true)
  echo "  GET /Library/VirtualFolders as ${LOGIN}: ${jf_libs_code}"
  [ "$jf_libs_code" = 200 ] ||
    { echo "the person cannot manage their own libraries: ${jf_libs_code}"; fail=1; }
  # This scenario runs the plain Arr pair and Lidarr, so the libraries are those
  # three, named for a person ("TV", "Movies", "Music") and typed by the marker
  # Jellyfin writes (Emby.Server.Implementations/Library/LibraryManager.cs:3844-3849
  # and :1674-1686 at v12.4): an untyped TV library is one nobody can browse.
  python3 - "$WORK/jf-libs.json" <<'PY' || fail=1
import json, sys
try:
    libs = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception as exc:
    sys.exit(f"Jellyfin's libraries could not be read: {exc}")
byPath = {}
for lib in libs:
    for loc in lib.get("Locations") or []:
        byPath[loc.rstrip("/")] = lib
want = {
    "/data/media/movies": ("Movies", "movies"),
    "/data/media/tv": ("TV", "tvshows"),
    "/data/media/music": ("Music", "music"),
}
problems = []
for path, (name, ctype) in want.items():
    lib = byPath.get(path)
    if not lib:
        problems.append(f"no library over {path}")
        continue
    if lib.get("Name") != name:
        problems.append(f"{path} is named {lib.get('Name')!r}, want {name!r}")
    if (lib.get("CollectionType") or "").lower() != ctype:
        problems.append(f"{path} has collection type {lib.get('CollectionType')!r}, want {ctype!r}")
    if not lib.get("ItemId"):
        problems.append(f"{path} has no ItemId for a refresh to name")
if problems:
    print("; ".join(problems))
    sys.exit(1)
PY
  jf_api "$jf_box_token" "https://${JELLYFIN_HOST}/Auth/Keys" >"$WORK/jf-keys.json" || true
  grep -q '"AppName":"s5n"' "$WORK/jf-keys.json" ||
    { echo "the Job minted no API key named s5n"; fail=1; }
  # The window as an outsider sees it: past the wizard, every once-anonymous call is
  # the app's own refusal. The spellings matter: Gateway API path matching is
  # case-sensitive and ASP.NET's routing is not.
  for spelling in /Startup/User /startup/user /STARTUP/USER; do
    jf_startup=$(curl -sS -X POST -H 'Content-Type: application/json' \
      -d '{"Name":"intruder","Password":"intruder-password"}' \
      -o /dev/null -w '%{http_code}' \
      --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${JELLYFIN_HOST}${spelling}" 2>/dev/null || true)
    echo "  POST https://${JELLYFIN_HOST}${spelling} from outside: ${jf_startup} (want 401/403)"
    case "$jf_startup" in
      401|403) ;;
      *) echo "an outsider's ${spelling} was not refused by Jellyfin (${jf_startup})"; fail=1 ;;
    esac
  done
  jf_drives=$(curl -sS -o /dev/null -w '%{http_code}' \
    --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${JELLYFIN_HOST}/Environment/Drives" 2>/dev/null || true)
  echo "  GET https://${JELLYFIN_HOST}/Environment/Drives unauthenticated: ${jf_drives} (want 401/403)"
  case "$jf_drives" in
    401|403) ;;
    *) echo "an outsider browsed the server's filesystem (${jf_drives})"; fail=1 ;;
  esac
  [ -z "$(jf_token intruder intruder-password)" ] ||
    { echo "an outsider claimed Jellyfin through the Gateway"; fail=1; }
  # A new sign-in for the same device replaces the token, so this is the one below uses.
  jf_user_token=$(jf_token "$LOGIN" "$jf_user_pw")
  [ -n "$jf_user_token" ] ||
    { echo "the person cannot sign in after the claim attempt"; fail=1; }

  # Through the Gateway the peer is the proxy's pod, so an app that trusts nothing
  # records that pod as the client and reads every request as its own network -- and
  # the endpoints it answers a local caller without a credential are then open to the
  # internet. The proof is the address recorded for this session: outside the proxy.
  jf_api "$jf_user_token" "https://${JELLYFIN_HOST}/System/Configuration/network" >"$WORK/jf-network.json" || true
  jf_api "$jf_user_token" "https://${JELLYFIN_HOST}/Sessions" >"$WORK/jf-sessions.json" || true
  python3 - "$WORK/jf-network.json" "$WORK/jf-sessions.json" "$LOGIN" <<'PYNET' || fail=1
import ipaddress, json, sys
try:
    network = json.load(open(sys.argv[1]))
    sessions = json.load(open(sys.argv[2]))
except Exception as exc:
    print("  Jellyfin's own report did not parse: %s" % exc)
    sys.exit(1)
proxies = network.get("KnownProxies") or network.get("knownProxies") or []
if not proxies:
    print("  KnownProxies is empty: the app is not told whose address to trust")
    sys.exit(1)
trusted = [ipaddress.ip_network(p, strict=False) for p in proxies]
rows = [s for s in sessions if (s.get("UserName") or s.get("userName")) == sys.argv[3]]
if not rows:
    print("  the app has no session for %s: nothing recorded the client's address" % sys.argv[3])
    sys.exit(1)
row = max(rows, key=lambda s: s.get("DateCreated") or s.get("dateCreated") or "")
remote = (row.get("RemoteEndPoint") or row.get("remoteEndPoint") or "").rsplit(":", 1)[0]
if not remote:
    print("  the session has no RemoteEndPoint")
    sys.exit(1)
addr = ipaddress.ip_address(remote)
if any(addr in net for net in trusted):
    print("  the server recorded the client as %s, inside the proxy network it trusts (%s): the forwarded address was ignored"
          % (remote, ", ".join(proxies)))
    sys.exit(1)
print("  KnownProxies: %s; the client it recorded: %s (outside them)" % (", ".join(proxies), remote))
PYNET

  # ---- a renewal, with the redirect and the narrowed listener in place -------
  # Triggered the way `cmctl renew` does: the Issuing condition set to
  # True/ManuallyTriggered, so cert-manager orders a new certificate and updates the
  # Secret in place. Deleting the Secret would be a different event -- Envoy drops :443
  # while the certificateRef is unresolved, which no renewal does. HTTPS is polled
  # throughout and must answer 200 with a new serial, and the solver's exact-path
  # route is caught while it exists: that precedence is what renewals depend on.
  log "renewal: a new order through the same port 80, with the redirect in place"
  old_serial=$(tls_serial "$cert")
  [ -n "$old_serial" ] || { echo "could not read the first certificate's serial"; fail=1; }
  stamp=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  if ! $K -n s5n-gateway patch certificate "$cert" --subresource=status --type=merge \
    -p "{\"status\":{\"conditions\":[{\"type\":\"Issuing\",\"status\":\"True\",\"reason\":\"ManuallyTriggered\",\"message\":\"e2e renewal\",\"lastTransitionTime\":\"${stamp}\"}]}}" >/dev/null; then
    echo "could not trigger the renewal"
    fail=1
  fi
  solver_seen=""
  new_serial=""
  https_ok=0
  https_bad=0
  for i in $(seq 1 240); do
    if [ -z "$solver_seen" ]; then
      # The solver route under renewal is this host's; another host's can be here at the same moment.
      solver=$($K -n s5n-gateway get httproute -o json 2>/dev/null | python3 -c '
import json, sys
domain = sys.argv[1]
items = json.load(sys.stdin).get("items", [])
for r in items:
    name = r["metadata"]["name"]
    if not name.startswith("cm-acme-http-solver"):
        continue
    if domain not in (r["spec"].get("hostnames") or []):
        continue
    ref = r["spec"]["parentRefs"][0]
    for rule in r["spec"].get("rules", []):
        for m in rule.get("matches", []):
            path = m.get("path", {})
            if path.get("type") == "Exact" and path.get("value", "").startswith("/.well-known/acme-challenge/"):
                print(name + " " + path["value"] + " " + str(ref.get("sectionName", "")))
                sys.exit(0)
' "$DOMAIN" || true)
      if [ -n "$solver" ]; then
        solver_seen=$(echo "$solver" | awk '{print $2}')
        solver_section=$(echo "$solver" | awk '{print $3}')
        [ -z "$solver_section" ] || { echo "the solver route pins the ${solver_section} listener instead of attaching to every admitting listener"; fail=1; }
        solver_code=$(curl -sS -o /dev/null -w '%{http_code}' \
          --resolve "${DOMAIN}:80:${gw_addr}" "http://${DOMAIN}${solver_seen}" || true)
        echo "  solver path ${solver_seen}: ${solver_code}"
        case "$solver_code" in
          301 | 302 | 307 | 308) echo "the solver's path was redirected"; fail=1 ;;
        esac
      fi
    fi
    code=$(curl -sS -o /dev/null -w '%{http_code}' \
      --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${DOMAIN}/sonarr/ping" 2>"$WORK/https.err" || true)
    if [ "$code" = 200 ]; then
      https_ok=$((https_ok + 1))
    else
      https_bad=$((https_bad + 1))
    fi
    new_serial=$(tls_serial "$cert")
    if [ -n "$new_serial" ] && [ "$new_serial" != "$old_serial" ]; then
      break
    fi
    sleep 1
  done
  echo "  HTTPS during the renewal: ${https_ok} answers 200, ${https_bad} did not"
  if [ "$https_bad" != 0 ]; then
    echo "HTTPS did not answer throughout the renewal:"
    sed -n '1,5p' "$WORK/https.err" 2>/dev/null || true
    fail=1
  fi
  [ "$https_ok" -gt 0 ] || { echo "HTTPS was never checked successfully during the renewal"; fail=1; }
  if [ -z "$solver_seen" ]; then
    # The route lives about as long as Pebble's validation sleep (5s); the new serial is the proof.
    echo "  the solver route was not observed (it exists only during the challenge)"
  fi
  echo "  certificate serial ${old_serial} -> ${new_serial}"
  if [ -z "$new_serial" ] || [ "$new_serial" = "$old_serial" ]; then
    echo "the renewal did not issue a new certificate"; fail=1
  fi
  $K -n s5n-gateway wait --for=condition=Ready "certificate/$cert" --timeout=180s ||
    { echo "the renewed Certificate never became Ready"; fail=1; }
  # Pebble generates its CA at startup; re-fetch it in case the pod restarted.
  re=$(curl -k -fsS "https://${gw_addr}:${PEBBLE_MGMT_PORT}/roots/0" 2>/dev/null || true)
  if [ -n "$re" ]; then
    printf '%s\n' "$re" >"$WORK/pebble-root.pem"
  fi
  https_code=$(https_get "$gw_addr" /sonarr/ping "$WORK/pebble-root.pem")
  echo "  renewed HTTPS: ${https_code}"
  [ "$https_code" = 200 ] || { echo "HTTPS did not answer after the renewal"; fail=1; }

  $K -n "$NS" wait --for=condition=Ready pod -l 'app.kubernetes.io/instance=s5n,s5n.io/app' --timeout=300s || fail=1
  # ---- the OIDC provider: both clients are Ready on the first install --------
  log "the provider: both clients, the issuer they dial, and the anchor"
  assert_oidc "$DOMAIN" qui QUI
  assert_oidc "$DOMAIN" autobrr AUTOBRR
  assert_oidc "$DOMAIN" filebrowser FILEBROWSER
  # ---- the sign-in itself ----------------------------------------------------
  # Ready proves a pod read the discovery document, not that anyone can sign in, so the
  # flow is run as a browser runs it for each client; a second account then shows the
  # client's policy is this seedbox's alone.
  log "the sign-in: every client's OIDC round trips, and the client that refuses another login"
  oidc_login qui /qui /qui/api/auth/me "$gw_addr" "$WORK/pebble-root.pem"
  oidc_refuses_another_login qui /qui "$gw_addr" "$WORK/pebble-root.pem"
  oidc_login autobrr /autobrr /autobrr/api/auth/validate "$gw_addr" "$WORK/pebble-root.pem"
  oidc_refuses_another_login autobrr /autobrr "$gw_addr" "$WORK/pebble-root.pem"
  oidc_login filebrowser /filebrowser "/filebrowser/api/users?username=self" "$gw_addr" "$WORK/pebble-root.pem"
  oidc_refuses_another_login filebrowser /filebrowser "$gw_addr" "$WORK/pebble-root.pem"

  # FileBrowser Quantum behind the same session and then behind its own: a client of the
  # login's provider, whose page a signed-in person gets and whose API needs its session.
  # Its listing of /data's top level proves the source the chart sealed is the claim.
  fb_code=$(curl -sS -o "$WORK/filebrowser-authed.html" -w '%{http_code}' \
    -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/filebrowser/" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/filebrowser/ with the session: ${fb_code}"
  [ "$fb_code" = 200 ] || { echo "the login did not give access to FileBrowser Quantum (${fb_code})"; fail=1; }
  grep -qi '<!doctype html' "$WORK/filebrowser-authed.html" ||
    { echo "the 200 was not FileBrowser Quantum's page"; fail=1; }
  # The edge's session alone opens the page and not the files.
  fb_api_code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$JAR" \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/filebrowser/api/resources/items?source=data&path=/" 2>/dev/null || true)
  echo "  GET /filebrowser/api/resources/items with the portal's cookie only: ${fb_api_code}"
  case "$fb_api_code" in
    401 | 403) : ;;
    *) echo "the app's API answered ${fb_api_code} to the edge's cookie alone: the chart's own login is not standing"; fail=1 ;;
  esac
  # The readiness path, asked as a browser asks it: the portal's cookie is what reaches
  # the app, which serves this one without a login of its own (the probe itself dials the
  # pod, past the edge).
  fb_health=$(curl -sS -o "$WORK/filebrowser-health.json" -w '%{http_code}' \
    -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/filebrowser/health" 2>/dev/null || true)
  echo "  GET /filebrowser/health with the session: ${fb_health}"
  [ "$fb_health" = 200 ] ||
    { echo "/filebrowser/health answered ${fb_health}: the chart's readiness path is not the one the app serves"; fail=1; }
  # The index is built after start, so the poll waits for the first scan. The jar is that file.
  fb_items=""
  for _ in $(seq 1 60); do
    fb_items=$(curl -sS -b "$WORK/oidc-filebrowser-jar.txt" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${DOMAIN}/filebrowser/api/resources/items?source=data&path=/" 2>/dev/null || true)
    case "$fb_items" in *'"downloads"'*'"media"'*) break ;; esac
    sleep 2
  done
  printf '%s' "$fb_items" >"$WORK/filebrowser-items.json"
  python3 - "$WORK/filebrowser-items.json" <<'PY' || fail=1
import json, sys
try:
    d = json.load(open(sys.argv[1], encoding="utf-8"))
except ValueError:
    print(f"the items API answered no JSON: {open(sys.argv[1]).read()[:200]!r}")
    sys.exit(1)
folders = set(d.get("folders") or [])
missing = {"downloads", "media"} - folders
if missing:
    print(f"FileBrowser Quantum's /data has no {', '.join(sorted(missing))}: {sorted(folders)}")
    sys.exit(1)
print(f"  FileBrowser Quantum lists /data: {sorted(folders)}")
PY
  # ---- the front door a browser meets ---------------------------------------
  # An API client never sees these: Tautulli's own login, its prefix, and a header
  # credential.
  log "the front door: signed in, an app under its prefix, and a header the edge ignores"
  assert_front_door "$gw_addr" "$WORK/pebble-root.pem"
  # ---- the dashboard: the page and the API it reads -------------------------
  log "the dashboard: the page and its app list behind the login"
  assert_dashboard "$gw_addr" "$WORK/pebble-root.pem"
  # ---- the one public page ---------------------------------------------------
  log "jfa-go: its admin page behind the login, its invite links public"
  assert_jfa_go "$gw_addr" "$WORK/pebble-root.pem"
  # ---- storage: box created the claims, and they are bound ----
  for kind in data config; do
    pv=${NS}-s5n-${kind}
    pvc=$pv
    pv_phase=$($K get pv "$pv" -o jsonpath='{.status.phase}')
    pvc_phase=$($K -n "$NS" get pvc "$pvc" -o jsonpath='{.status.phase}')
    pv_manager=$($K get pv "$pv" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}')
    pv_path=$($K get pv "$pv" -o jsonpath='{.spec.hostPath.path}')
    pv_claim=$($K get pv "$pv" -o jsonpath='{.spec.claimRef.name}')
    pv_reclaim=$($K get pv "$pv" -o jsonpath='{.spec.persistentVolumeReclaimPolicy}')
    pvc_volume=$($K -n "$NS" get pvc "$pvc" -o jsonpath='{.spec.volumeName}')
    pvc_class=$($K -n "$NS" get pvc "$pvc" -o jsonpath='{.spec.storageClassName}')
    echo "  ${pv}: ${pv_phase} -> ${pvc}/${pvc_phase} (path ${pv_path}, claimRef ${pv_claim}, reclaim ${pv_reclaim}, managed-by ${pv_manager}, volumeName ${pvc_volume}, class '${pvc_class}')"
    [ "$pv_phase" = Bound ] || fail=1
    [ "$pvc_phase" = Bound ] || fail=1
    [ "$pv_manager" = box ] || fail=1
    [ "$pv_claim" = "$pvc" ] || fail=1
    [ "$pv_reclaim" = Retain ] || fail=1
    [ "$pvc_volume" = "$pv" ] || fail=1
    [ -z "$pvc_class" ] || fail=1
  done
  # shellcheck disable=SC2086 # NS is the run's constant, set by hack/e2e-box.sh
  [ "$($K get pv ${NS}-s5n-data -o jsonpath='{.spec.hostPath.path}')" = /srv/s5n/data ] || fail=1
  # shellcheck disable=SC2086 # NS is the run's constant, set by hack/e2e-box.sh
  [ "$($K get pv ${NS}-s5n-config -o jsonpath='{.spec.hostPath.path}')" = /srv/s5n/config ] || fail=1

  # ---- the namespace: box created it, at restricted ----
  # configure owns it on a fresh cluster, so it is what proves the claims could be written.
  # The labels are root's `adduser`: enforce admits a pod, audit and warn say the same.
  ns_label() { $K get namespace "$NS" -o jsonpath="{.metadata.labels.pod-security\.kubernetes\.io/$1}"; }
  ns_enforce=$(ns_label enforce); ns_audit=$(ns_label audit); ns_warn=$(ns_label warn)
  ns_manager=$($K get namespace "$NS" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}')
  echo "  namespace ${NS}: enforce=${ns_enforce} audit=${ns_audit} warn=${ns_warn} managed-by=${ns_manager}"
  [ "$ns_enforce" = restricted ] || { echo "the namespace does not enforce restricted"; fail=1; }
  [ "$ns_audit" = restricted ] || { echo "the namespace does not audit restricted"; fail=1; }
  [ "$ns_warn" = restricted ] || { echo "the namespace does not warn restricted"; fail=1; }
  # ---- admission: a seedbox namespace may not touch the login ----------------
  # A namespace-scoped kubeconfig can write a SecurityPolicy in its own namespace, and
  # Envoy Gateway lets a route-targeted policy override the Gateway's -- a working
  # bypass. The bindings root creates at adduser refuse it (hack/render-grant is the same
  # renderer), and the grant's own port and uid:gid are used so the peers Service and the
  # chart's pods are admitted too.
  log "admission: the login cannot be removed or overridden from ${NS}"
  go run ./hack/render-grant charts/s5n "$NS" "${TORRENT_PORT:-}" NodePort \
    "$SEEDBOX_PUID" "$SEEDBOX_PGID" | $K apply -f - >/dev/null
  $K apply -f - >/dev/null <<EOF
apiVersion: v1
kind: ServiceAccount
metadata:
  name: box-user
  namespace: ${NS}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: box-user
  namespace: ${NS}
rules:
  - apiGroups: ["*"]
    resources: ["*"]
    verbs: ["*"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: box-user
  namespace: ${NS}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: box-user
subjects:
  - kind: ServiceAccount
    name: box-user
    namespace: ${NS}
EOF
  SA="system:serviceaccount:${NS}:box-user"
  denied=""
  # The object has to be one the API server would otherwise accept: the CRD's schema is
  # checked first, so a fixture missing extAuth's http block never reaches the policy.
  # This one is a working bypass; only the grant's policy stands in its way.
  for i in $(seq 1 30); do
    if ! $K --as="$SA" -n "$NS" create --dry-run=server -f - >"$WORK/login-deny.txt" 2>&1 <<'EOF'
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: SecurityPolicy
metadata:
  name: e2e-bypass
spec:
  targetRefs:
    - group: gateway.networking.k8s.io
      kind: HTTPRoute
      name: sonarr
  extAuth:
    failOpen: true
    http:
      backendRefs:
        - name: authelia
          namespace: s5n-system
          port: 9091
      path: /api/authz/ext-authz/
EOF
    then
      grep -q "the login in front of the Gateway is root's" "$WORK/login-deny.txt" && { denied=yes; break; }
    fi
    sleep 1
  done
  echo "  a SecurityPolicy create in ${NS} as the user: ${denied:-allowed}"
  [ "$denied" = yes ] || {
    cat "$WORK/login-deny.txt" 2>/dev/null || true
    echo "a seedbox user could write a SecurityPolicy over the login"
    fail=1
  }

  # ---- admission: a route may not reach the sign-in path ---------------------
  # Authelia serves ^/auth without a login and Gateway API gives the request to the most
  # specific route, so a user's HTTPRoute under /auth would be served unauthenticated.
  log "admission: a route under /auth cannot be created from ${NS}"
  # The fixture is otherwise accepted; the path is the only thing under test.
  httproute() { # <name> <type> <path>
    cat <<EOF
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: $1
spec:
  parentRefs:
    - name: s5n
      namespace: s5n-gateway
  rules:
    - matches:
        - path:
            type: $2
            value: "$3"
      backendRefs:
        - name: sonarr
          port: 8989
EOF
  }
  # The binding lands a moment after the grant: a dry-run admitted meanwhile is retried.
  deny_route() { # <name> <type> <path> <message> <out>
    local name=$1 type=$2 path=$3 want=$4 out=$5
    : >"$out"
    for _ in $(seq 1 30); do
      if httproute "$name" "$type" "$path" |
        $K --as="$SA" -n "$NS" create --dry-run=server -f - >"$out" 2>&1; then
        sleep 1
        continue
      fi
      grep -q "$want" "$out"
      return
    done
    return 1
  }
  allow_route() { # <namespace> <name> <type> <path> <out>
    httproute "$2" "$3" "$4" |
      $K --as="$SA" -n "$1" create --dry-run=server -f - >"$5" 2>&1
  }
  auth_case() { # <label> <name> <type> <path> <message>
    if deny_route "$2" "$3" "$4" "$5" "$WORK/auth-$2.txt"; then
      echo "  $1: denied ($(sed -n 's/.*denied request: //p' "$WORK/auth-$2.txt" | head -1))"
    else
      echo "  $1: admitted, or refused for another reason"
      cat "$WORK/auth-$2.txt" || true
      fail=1
    fi
  }
  auth_case "PathPrefix /auth/x" e2e-auth-prefix PathPrefix /auth/x \
    "s5n: /auth is root's sign-in path; a seedbox route may not match it"
  auth_case "Exact /auth" e2e-auth-exact Exact /auth \
    "s5n: /auth is root's sign-in path; a seedbox route may not match it"
  auth_case "RegularExpression /a.th/.*" e2e-auth-regex RegularExpression "/a.th/.*" \
    "may not use a RegularExpression path"
  # The CRD allows %61, so this reaches the policy; if a future CRD refuses it, this says which layer.
  auth_case "PathPrefix /%61uth/x" e2e-auth-percent PathPrefix "/%61uth/x" \
    "may not use a percent-encoded path"
  if allow_route "$NS" e2e-auth-neighbour PathPrefix /authx "$WORK/auth-neighbour.txt"; then
    echo "  PathPrefix /authx: admitted"
  else
    echo "  PathPrefix /authx: refused"
    cat "$WORK/auth-neighbour.txt" || true
    fail=1
  fi
  # The policy is bound to one namespace: the same route in an unbound one is admitted.
  $K create namespace s5n-e2e-unbound --dry-run=client -o yaml | $K apply -f - >/dev/null
  $K apply -f - >/dev/null <<EOF
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: box-user
  namespace: s5n-e2e-unbound
rules:
  - apiGroups: ["gateway.networking.k8s.io"]
    resources: ["httproutes"]
    verbs: ["create"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: box-user
  namespace: s5n-e2e-unbound
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: box-user
subjects:
  - kind: ServiceAccount
    name: box-user
    namespace: ${NS}
EOF
  if allow_route s5n-e2e-unbound e2e-auth-unbound PathPrefix /auth/x "$WORK/auth-unbound.txt"; then
    echo "  PathPrefix /auth/x in an unbound namespace: admitted"
  else
    echo "  an unbound namespace refused /auth/x: the policy is not scoped"
    cat "$WORK/auth-unbound.txt" || true
    fail=1
  fi

  # ---- admission: a pod runs as the grant's uid and gid -----------------------
  # Pod Security restricted refuses uid 0 and says nothing about the rest, so the grant's
  # own pair is what holds a pod to this seedbox's user. Every fixture carries a blessed
  # image and a restricted security context, so the id in each case is the only reason
  # left to refuse it; the first two are the chart's own shape and must be admitted.
  log "admission: a pod may only run as its seedbox's own uid and gid in ${NS}"
  # idpod <name> <pod securityContext> <container securityContext>: "none" leaves that
  # level's securityContext out.
  idpod() {
    local name=$1 podctx=$2 containerctx=$3
    printf 'apiVersion: v1\nkind: Pod\nmetadata:\n  name: %s\nspec:\n  restartPolicy: Never\n' "$name"
    [ "$podctx" = none ] || printf '  securityContext:\n%s\n' "$podctx"
    printf '  containers:\n    - name: probe\n      image: %s\n      securityContext:\n' "$IMAGE"
    printf '        allowPrivilegeEscalation: false\n        capabilities: {drop: ["ALL"]}\n'
    [ "$containerctx" = none ] || printf '%s\n' "$containerctx"
  }
  # ctx <indent> <uid|none> <gid|none> [fsGroup|none] [supplementalGroups]: one
  # restricted-valid block at that indent.
  ctx() {
    local pad=$1 uid=$2 gid=$3 fs=${4:-none} sup=${5:-}
    [ "$uid" = none ] || printf '%srunAsUser: %s\n' "$pad" "$uid"
    [ "$gid" = none ] || printf '%srunAsGroup: %s\n' "$pad" "$gid"
    [ "$fs" = none ] || printf '%sfsGroup: %s\n' "$pad" "$fs"
    [ -z "$sup" ] || printf '%ssupplementalGroups: %s\n' "$pad" "$sup"
    printf '%srunAsNonRoot: true\n%sseccompProfile: {type: RuntimeDefault}\n' "$pad" "$pad"
  }
  granted_pod=$(ctx '    ' "$SEEDBOX_PUID" "$SEEDBOX_PGID" "$SEEDBOX_PGID")
  granted_container=$(ctx '        ' "$SEEDBOX_PUID" "$SEEDBOX_PGID")
  # A dry run creates nothing; the binding lands a moment after the grant, so a denial is
  # retried the way the routes above are.
  id_case() { # id_case <label> <name> <pod ctx> <container ctx> <allow|deny> <message>
    local label=$1 name=$2 podctx=$3 containerctx=$4 verdict=$5 want=$6
    local out="$WORK/ids-$name.txt"
    : >"$out"
    for _ in $(seq 1 30); do
      if idpod "$name" "$podctx" "$containerctx" |
        $K --as="$SA" -n "$NS" create --dry-run=server -f - >"$out" 2>&1; then
        if [ "$verdict" = allow ]; then echo "  ${label}: admitted"; return 0; fi
        sleep 1
        continue
      fi
      if [ "$verdict" = deny ] && grep -q "$want" "$out"; then
        echo "  ${label}: denied ($(sed -n 's/.*denied request: //p' "$out" | head -1))"
        return 0
      fi
      if [ "$verdict" = allow ]; then
        echo "  ${label}: refused"
      else
        echo "  ${label}: admitted, or refused for another reason"
      fi
      sed 's/^/    /' "$out" || true
      fail=1
      return 0
    done
    echo "  ${label}: no answer from the API server"
    fail=1
  }
  # id_workload_podspec <indent> <uid>: a restricted pod spec body for a workload
  # template, running as the grant's gid and the given uid.
  id_workload_podspec() {
    local pad=$1 uid=$2
    cat <<EOF
${pad}securityContext:
${pad}  runAsUser: $uid
${pad}  runAsGroup: $SEEDBOX_PGID
${pad}  runAsNonRoot: true
${pad}  seccompProfile: {type: RuntimeDefault}
${pad}containers:
${pad}  - name: probe
${pad}    image: $IMAGE
${pad}    securityContext:
${pad}      allowPrivilegeEscalation: false
${pad}      capabilities: {drop: ["ALL"]}
EOF
  }
  # id_workload <kind> <name> <uid>: one workload manifest with a pod template,
  # carrying a blessed image and a restricted security context at the given uid.
  id_workload() {
    local kind=$1 name=$2 uid=$3
    case "$kind" in
      Deployment|StatefulSet|DaemonSet|ReplicaSet)
        cat <<EOF
apiVersion: apps/v1
kind: $kind
metadata:
  name: $name
spec:
EOF
        if [ "$kind" = StatefulSet ]; then printf '  serviceName: %s\n' "$name"; fi
        cat <<EOF
  selector:
    matchLabels:
      app: $name
  template:
    metadata:
      labels:
        app: $name
    spec:
EOF
        id_workload_podspec '      ' "$uid"
        ;;
      ReplicationController)
        cat <<EOF
apiVersion: v1
kind: ReplicationController
metadata:
  name: $name
spec:
  selector:
    app: $name
  template:
    metadata:
      labels:
        app: $name
    spec:
EOF
        id_workload_podspec '      ' "$uid"
        ;;
      Job)
        cat <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: $name
spec:
  template:
    metadata:
      labels:
        app: $name
    spec:
      restartPolicy: Never
EOF
        id_workload_podspec '      ' "$uid"
        ;;
      CronJob)
        cat <<EOF
apiVersion: batch/v1
kind: CronJob
metadata:
  name: $name
spec:
  schedule: "*/5 * * * *"
  jobTemplate:
    spec:
      template:
        metadata:
          labels:
            app: $name
        spec:
          restartPolicy: Never
EOF
        id_workload_podspec '          ' "$uid"
        ;;
      *)
        echo "id_workload: unknown kind ${kind}" >&2
        return 1
        ;;
    esac
  }
  # id_workload_case <kind> <name>: the same workload template at the grant's uid
  # (admitted) and at another uid (refused by the uid policy). The two manifests
  # differ only in runAsUser.
  id_workload_case() {
    local kind=$1 name=$2
    local allowed="$WORK/ids-${kind}-allow.txt" denied="$WORK/ids-${kind}-deny.txt"
    if id_workload "$kind" "$name" "$SEEDBOX_PUID" |
      $K --as="$SA" -n "$NS" create --dry-run=server -f - >"$allowed" 2>&1; then
      echo "  ${kind} at the grant's uid: admitted"
    else
      echo "  ${kind} at the grant's uid: refused"
      sed 's/^/    /' "$allowed" || true
      fail=1
      return 0
    fi
    if id_workload "$kind" "$name" 65534 |
      $K --as="$SA" -n "$NS" create --dry-run=server -f - >"$denied" 2>&1; then
      echo "  ${kind} at another uid: admitted"
      sed 's/^/    /' "$denied" || true
      fail=1
      return 0
    fi
    if grep -q "a container may only run as its seedbox's own uid" "$denied"; then
      echo "  ${kind} at another uid: denied ($(sed -n 's/.*denied request: //p' "$denied" | head -1))"
    else
      echo "  ${kind} at another uid: refused for another reason"
      sed 's/^/    /' "$denied" || true
      fail=1
    fi
  }
  id_case "the chart's own shape" e2e-ids-granted "$granted_pod" none allow ""
  # A container's own id wins over the pod's, so this pair is the grant's.
  id_case "ids set per container" e2e-ids-container \
    "$(ctx '    ' 65534 65534)" "$granted_container" allow ""
  id_case "another uid" e2e-ids-uid "$(ctx '    ' 65534 "$SEEDBOX_PGID")" none deny \
    "a container may only run as its seedbox's own uid"
  id_case "no runAsUser at all" e2e-ids-nouid "$(ctx '    ' none "$SEEDBOX_PGID")" none deny \
    "a container may only run as its seedbox's own uid"
  id_case "a container that overrides the pod's uid" e2e-ids-cuid \
    "$granted_pod" "$(ctx '        ' 65534 "$SEEDBOX_PGID")" deny \
    "a container may only run as its seedbox's own uid"
  id_case "runAsGroup 0" e2e-ids-gid0 "$(ctx '    ' "$SEEDBOX_PUID" 0)" none deny \
    "a container may only run as its seedbox's own gid"
  id_case "fsGroup another gid" e2e-ids-fsgroup \
    "$(ctx '    ' "$SEEDBOX_PUID" "$SEEDBOX_PGID" 65534)" none deny \
    "fsGroup may only be its seedbox's own gid"
  id_case "supplementalGroups [0]" e2e-ids-sup \
    "$(ctx '    ' "$SEEDBOX_PUID" "$SEEDBOX_PGID" none '[0]')" none deny \
    "supplementalGroups may only name its seedbox's own gid"
  # Every workload template the policy matches gets the same pair: admitted at the
  # grant's uid, refused at another, with the manifests differing only in runAsUser.
  log "admission: each workload template is held to the seedbox's own uid"
  id_workload_case Deployment e2e-ids-deployment
  id_workload_case StatefulSet e2e-ids-statefulset
  id_workload_case DaemonSet e2e-ids-daemonset
  id_workload_case ReplicaSet e2e-ids-replicaset
  id_workload_case Job e2e-ids-job
  id_workload_case CronJob e2e-ids-cronjob
  id_workload_case ReplicationController e2e-ids-rc
  # `kubectl debug` writes `pods/ephemeralcontainers`, which a rule for pods does not
  # match: the pod here is admitted at the grant's ids, so only a debug container at
  # another uid can be refused.
  log "admission: a debug container may not run as another uid either"
  idpod e2e-ids-debug "$granted_pod" none |
    $K --as="$SA" -n "$NS" create -f - >/dev/null ||
    { echo "the grant's own pod was refused"; fail=1; }
  debug_patch='{"spec":{"ephemeralContainers":[{"name":"dbg","image":"'"$IMAGE"'","securityContext":{"runAsUser":65534,"runAsGroup":'"$SEEDBOX_PGID"',"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}'
  if $K --as="$SA" -n "$NS" patch pod e2e-ids-debug --subresource=ephemeralcontainers \
    --type=merge -p "$debug_patch" >"$WORK/ids-debug.txt" 2>&1; then
    echo "  a debug container at another uid: admitted"; fail=1
  else
    if grep -q "a container may only run as its seedbox's own uid" "$WORK/ids-debug.txt"; then
      echo "  a debug container at another uid: denied"
    else
      echo "  a debug container at another uid: refused for another reason"; cat "$WORK/ids-debug.txt"; fail=1
    fi
  fi
  $K --as="$SA" -n "$NS" delete pod e2e-ids-debug --ignore-not-found >/dev/null 2>&1 || true

  # Zero writes includes the storage: the same resourceVersions after apply 2.
  storage_before=$(storage_state)
  ns_before=$($K get namespace "$NS" -o jsonpath='{.metadata.resourceVersion}')

  rev1=$(revision); secrets1=$(release_secrets)
  echo "release revision ${rev1} (${secrets1} release secrets)"
  [ "$rev1" = 1 ] || { echo "first apply is not revision 1"; fail=1; }

  # ---- bootstrap 2: nothing installed, nothing to install -------------------
  # The platform's idempotence contract: the probes find the CRDs and an Accepted
  # GatewayClass, the releases are at their pins, and box's objects are applies it
  # already owns. A second bootstrap may only verify -- no Helm revision, no changed
  # resourceVersion, both seedbox files byte-identical. MetalLB is box's own release at
  # its pin, which is itself the answer the question looks for.
  platform_state() {
    echo "releases=$(helm_revision envoy-gateway-system),$(helm_revision metallb-system),$(helm_revision "$NS")"
    echo "gatewayclass=$($K get gatewayclass eg -o json | platform_spec)"
    echo "gateway=$($K -n s5n-gateway get gateway s5n -o json | platform_spec)"
    echo "pool=$($K -n metallb-system get ipaddresspool s5n-pool -o json | platform_spec)"
    echo "l2=$($K -n metallb-system get l2advertisement s5n-l2 -o json | platform_spec)"
    echo "issuer-le=$($K get clusterissuer s5n-letsencrypt -o json | platform_spec)"
    echo "issuer-ss=$($K get clusterissuer s5n-selfsigned -o json | platform_spec)"
    for p in s5n-blessed-images s5n-granted-service s5n-granted-ids s5n-no-login-changes s5n-no-auth-routes; do
      echo "vap-${p}=$($K get validatingadmissionpolicy "$p" -o json | platform_spec)"
    done
    echo "s5n-system=$($K get namespace s5n-system -o json | platform_spec)"
  }
  platform_before=$(platform_state)
  grant_before2=$(sha256sum "$WORK/grant.yaml" | cut -d' ' -f1)
  values_before2=$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)
  unit_before2=$(unit_state)

  # The second bootstrap re-applies gateway.yaml under manager box with the Certificate
  # already Ready. Under the old design that re-opened the shared listener between the
  # two writes and served /sonarr/ in plaintext, so the app path is polled throughout:
  # every sample is the 301 to HTTPS.
  port80_window="$WORK/port80-window.log"
  : >"$port80_window"
  rm -f "$WORK/port80-stop"
  (
    while [ ! -e "$WORK/port80-stop" ]; do
      window_code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 3 \
        --resolve "${DOMAIN}:80:${gw_addr}" "http://${DOMAIN}/sonarr/" 2>/dev/null || true)
      printf '%s\n' "$window_code" >>"$port80_window"
      sleep 0.2
    done
  ) &
  port80_poll=$!

  log "box bootstrap: a second run must install nothing and change nothing"
  if bootstrap "$WORK/bootstrap2.txt"; then
    cat "$WORK/bootstrap2.txt"
  else
    cat "$WORK/bootstrap2.txt"; fail=1
  fi
  touch "$WORK/port80-stop"
  wait "$port80_poll" || true
  port80_samples=$(grep -c . "$port80_window" || true)
  port80_200=$(grep -cx 200 "$port80_window" || true)
  port80_redirect=$(grep -cx 301 "$port80_window" || true)
  port80_other=$(grep -vxE '301|000' "$port80_window" | grep -c . || true)
  echo "  port 80 during the second bootstrap: ${port80_samples} samples, ${port80_redirect} x 301, ${port80_200} x 200, ${port80_other} other"
  [ "$port80_samples" -gt 0 ] || { echo "the second bootstrap was too quick to sample port 80"; fail=1; }
  [ "$port80_redirect" -gt 0 ] || { echo "port 80 never redirected an app path during the second bootstrap"; fail=1; }
  if [ "$port80_200" != 0 ]; then
    echo "port 80 served the app in plaintext during the second bootstrap:"
    grep -n '^200$' "$port80_window" | head -5 || true
    fail=1
  fi
  if [ "$port80_other" != 0 ]; then
    echo "port 80 answered something other than the redirect during the second bootstrap:"
    grep -vxE '301|000' "$port80_window" | sort | uniq -c | head -5 || true
    fail=1
  fi
  grep -qE "^  = .*MetalLB ${METALLB_CHART_VERSION}" "$WORK/bootstrap2.txt" ||
    { echo "the second run did not verify MetalLB";
      grep -E "^  = " "$WORK/bootstrap2.txt" | head -2; fail=1; }
  # box's own MetalLB is the answer, so the second run does not ask or wait.
  if grep -q "getting an address" "$WORK/bootstrap2.txt"; then
    echo "the second run asked whether the Gateway needed MetalLB it already owns"; fail=1
  fi
  # Envoy Gateway is used, not managed, once its CRDs and an Accepted class are there.
  if grep -q "envoy-gateway" "$WORK/bootstrap2.txt"; then
    echo "the second run took the Envoy Gateway release back over"; fail=1
  fi
  # cert-manager is by then a working install its own probe uses, so it is left alone.
  if grep -qE '^\s+[+~] cert-manager ' "$WORK/bootstrap2.txt"; then
    echo "the second run took the cert-manager release back over"; fail=1
  fi
  if grep -qE "^\s+[+?] (Envoy Gateway|MetalLB) " "$WORK/bootstrap2.txt"; then
    echo "the second run planned an install on an installed platform"; fail=1
  fi
  grep -q "already says this" "$WORK/bootstrap2.txt" || { echo "the second configure did not say the grant was already right"; fail=1; }
  grep -q "nothing to change" "$WORK/bootstrap2.txt" || { echo "the second configure did not say nothing to change"; fail=1; }
  no_probe_service
  # The login must be as still as the platform: the same configuration, pod template
  # annotation and SecurityPolicy. A restarted pod would be a changed hash, so its uid is
  # the assertion; the session cookie from before is the user-visible half.
  authelia_uid_after=$($K -n s5n-system get pod -l app.kubernetes.io/name=authelia -o jsonpath='{.items[0].metadata.uid}' || true)
  echo "  login pod uid: ${authelia_uid} -> ${authelia_uid_after}"
  [ "$authelia_uid_after" = "$authelia_uid" ] ||
    { echo "the second bootstrap restarted the login (a changed configuration rolls the pod)"; fail=1; }
  session_after=$(curl -sS -o /dev/null -w '%{http_code}' -b "$JAR" \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/" 2>/dev/null || true)
  echo "  the session from before the second bootstrap: ${session_after}"
  [ "$session_after" = 200 ] || { echo "the second bootstrap logged everyone out"; fail=1; }

  platform_after=$(platform_state)
  if [ "$platform_after" != "$platform_before" ]; then
    echo "the second bootstrap touched the platform"
    echo "  before: ${platform_before}"
    echo "  after:  ${platform_after}"
    fail=1
  else
    echo "platform untouched: ${platform_after}"
  fi
  # Each host's two listeners have their own manager, so neither apply removes the other's.
  https_after=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="https-box-example-test")].port}')
  http_host_after=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http-box-example-test")].port}')
  http_after=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http")].allowedRoutes.namespaces.from}')
  [ "$https_after" = 443 ] ||
    { echo "the second bootstrap dropped the HTTPS listener (port ${https_after})"; fail=1; }
  [ "$http_host_after" = 80 ] ||
    { echo "the second bootstrap dropped the host's port-80 listener (port ${http_host_after})"; fail=1; }
  [ "$http_after" = All ] ||
    { echo "the second bootstrap narrowed the shared http listener (from ${http_after})"; fail=1; }

  # Which manager owns which listener, from the Gateway's managedFields: the generic
  # http listener is box's, each host's two have a manager each, and no field is owned
  # by two box managers, so no bootstrap can flip one under the other.
  $K -n s5n-gateway get gateway s5n -o json --show-managed-fields | python3 -c '
import json, sys
g = json.load(sys.stdin)
want = {
    "box": {"http"},
    "box-tls-box-example-test-http": {"http-box-example-test"},
    "box-tls-box-example-test-https": {"https-box-example-test"},
}
got = {}
for entry in g["metadata"].get("managedFields") or []:
    manager = entry.get("manager", "")
    listeners = (entry.get("fieldsV1") or {}).get("f:spec", {}).get("f:listeners", {})
    names = set()
    for key in listeners:
        if key.startswith("k:"):
            names.add(json.loads(key[2:])["name"])
    if names:
        got.setdefault(manager, set()).update(names)
print("  managedFields listeners:", {m: sorted(v) for m, v in sorted(got.items())})
for manager, names in want.items():
    if got.get(manager) != names:
        print("manager %s owns %s, want %s" % (manager, sorted(got.get(manager, [])), sorted(names)))
        sys.exit(1)
owner = {}
for manager, names in got.items():
    for name in names:
        if name in owner:
            print("listener %s is owned by both %s and %s" % (name, owner[name], manager))
            sys.exit(1)
        owner[name] = manager
' || { echo "the Gateway's listeners are not owned one-manager-each"; fail=1; }

  # After the re-apply the app path on port 80 is still the redirect and its Allow is
  # still there. A different host name with no certificate still reaches the generic
  # listener, where the login refuses the plain-HTTP target outright (400, before any
  # rule) -- so not even /ping answers: a host without a certificate stays closed on
  # port 80. The route written here is the one a second, certificate-less box would own.
  http_code=$(curl -sS -D "$WORK/http-headers2" -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:80:${gw_addr}" "http://${DOMAIN}/sonarr/" || true)
  echo "  HTTP ${DOMAIN}/sonarr/ after the second bootstrap: ${http_code}"
  [ "$http_code" = 301 ] || { echo "an app path on port 80 answered ${http_code} after the second bootstrap, want the 301"; fail=1; }
  grep -qi "^location: https://${DOMAIN}/sonarr/" "$WORK/http-headers2" ||
    { echo "the redirect after the second bootstrap does not point at HTTPS"; fail=1; }
  nl_after=$($K -n s5n-gateway get securitypolicy s5n-no-login-box-example-test -o jsonpath='{.spec.authorization.defaultAction}' 2>/dev/null || true)
  [ "$nl_after" = Allow ] || { echo "the second bootstrap removed the port-80 Allow"; fail=1; }
  $K apply -f - >/dev/null <<EOF
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: e2e-other-host
  namespace: ${NS}
spec:
  parentRefs:
    - name: s5n
      namespace: s5n-gateway
  hostnames:
    - other.example.test
  rules:
    - matches:
        - path:
            type: PathPrefix
            value: /sonarr
      backendRefs:
        - name: sonarr
          port: 8989
EOF
  other_code=""
  for i in $(seq 1 30); do
    other_code=$(curl -sS -o /dev/null -w '%{http_code}' \
      --resolve "other.example.test:80:${gw_addr}" "http://other.example.test/sonarr/ping" || true)
    [ "$other_code" = 400 ] && break
    sleep 1
  done
  echo "  HTTP other.example.test/sonarr/ping (no certificate): ${other_code}"
  [ "$other_code" = 400 ] ||
    { echo "a host with no certificate answered ${other_code} on plain HTTP: the login must refuse its route (400, an http target) rather than serve it"; fail=1; }
  $K -n "$NS" delete httproute e2e-other-host --ignore-not-found >/dev/null || fail=1
  [ "$(sha256sum "$WORK/grant.yaml" | cut -d' ' -f1)" = "$grant_before2" ] ||
    { echo "the second bootstrap rewrote the grant"; fail=1; }
  [ "$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)" = "$values_before2" ] ||
    { echo "the second bootstrap rewrote the values file"; fail=1; }

  # Root's config and the timer are box's too: the file is root's from bootstrap's write
  # on, and units whose bytes are unchanged are not written again (a rewrite would
  # restart the timer for no reason).
  [ "$(sha256sum "$conf" | cut -d' ' -f1)" = "$conf_sha" ] ||
    { echo "the second bootstrap rewrote box.yaml"; fail=1; }
  unit_after=$(unit_state)
  if [ "$unit_after" != "$unit_before2" ]; then
    echo "the second bootstrap rewrote the timer's units"
    echo "  before: ${unit_before2}"
    echo "  after:  ${unit_after}"
    fail=1
  else
    echo "the timer's units are untouched: ${unit_after}"
  fi
  if grep -q "systemctl" "$WORK/bootstrap2.txt"; then
    echo "the second bootstrap ran systemctl: $(grep -m1 "systemctl" "$WORK/bootstrap2.txt")"; fail=1
  fi

  # ---- configure 2: the same answers ---------------------------------------------
  # Every question is prefilled from the files, so identical answers splice nothing and
  # both files come out byte for byte; its apply then has nothing to change.
  log "box configure: the same answers must splice nothing and apply nothing"
  grant_before=$(sha256sum "$WORK/grant.yaml" | cut -d' ' -f1)
  values_before=$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)
  if configure "$WORK/apply2.txt"; then
    cat "$WORK/apply2.txt"
  else
    cat "$WORK/apply2.txt"; fail=1
  fi
  grant_after=$(sha256sum "$WORK/grant.yaml" | cut -d' ' -f1)
  values_after=$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)
  echo "grant   ${grant_before} -> ${grant_after}"
  echo "values  ${values_before} -> ${values_after}"
  [ "$grant_before" = "$grant_after" ] || { echo "the second configure spliced into the grant"; fail=1; }
  [ "$values_before" = "$values_after" ] || { echo "the second configure spliced into the values file"; fail=1; }
  # The peer port is where the first run left it: a re-run keeps the grant's port.
  assert_torrent_port "after the second configure" "$TORRENT_PORT"
  grep -q "already says this" "$WORK/apply2.txt" || { echo "configure did not say the grant was already right"; fail=1; }
  grep -q "nothing to change" "$WORK/apply2.txt" || { echo "box did not say nothing to change"; fail=1; }
  rev2=$(revision); secrets2=$(release_secrets)
  echo "release revision ${rev2} (${secrets2} release secrets)"
  # Zero writes: no Helm revision, no release secret and no duplicated app state.
  [ "$rev2" = "$rev1" ] || { echo "the unchanged apply created revision ${rev2}"; fail=1; }
  [ "$secrets2" = "$secrets1" ] || { echo "the unchanged apply wrote a release secret"; fail=1; }
  storage_after=$(storage_state)
  if [ "$storage_after" != "$storage_before" ]; then
    echo "the unchanged apply touched storage"
    echo "  before: ${storage_before}"
    echo "  after:  ${storage_after}"
    fail=1
  else
    echo "storage untouched: ${storage_after}"
  fi
  ns_after=$($K get namespace "$NS" -o jsonpath='{.metadata.resourceVersion}')
  if [ "$ns_after" != "$ns_before" ]; then
    echo "the unchanged apply touched the namespace"
    echo "  before: ${ns_before}"
    echo "  after:  ${ns_after}"
    fail=1
  else
    echo "namespace untouched: ${ns_after}"
  fi

  # ---- the timer's wake: due, then not due, then off -------------------------
  # A wake follows update.json's last check: the first on a box that never checked is
  # due, and on the newest release it is a registry listing and nothing else; the second
  # wake, seconds later, is not due at all.
  update_state="$WORK/update.json"
  revision_before_wake=$(revision)
  last_before=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("lastCheck") or "")' "$update_state" 2>/dev/null || true)
  echo "  last check before the wake: '${last_before}'"
  log "box update --timer: a due wake on a box that is already current"
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/update-wake.txt" 2>&1; then
    cat "$WORK/update-wake.txt"
  else
    cat "$WORK/update-wake.txt"; fail=1
  fi
  grep -qF "s5n ${CHART_VERSION} is current" "$WORK/update-wake.txt" ||
    { echo "the due wake did not check the registry and find the box current:"; grep -i "current\|chart" "$WORK/update-wake.txt" | head -5; fail=1; }
  revision_after_wake=$(revision)
  [ "$revision_after_wake" = "$revision_before_wake" ] ||
    { echo "the due wake moved the release to revision ${revision_after_wake} (was ${revision_before_wake})"; fail=1; }
  last_after=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("lastCheck") or "")' "$update_state") || true
  echo "  last check after the due wake: '${last_after}'"
  [ -n "$last_after" ] ||
    { echo "the due wake did not record when it checked: the next wake would be due again"; fail=1; }

  log "box update --timer: the next wake is not due, so it asks the registry nothing"
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/update-wake2.txt" 2>&1; then
    cat "$WORK/update-wake2.txt"
  else
    cat "$WORK/update-wake2.txt"; fail=1
  fi
  if grep -q "^chart: " "$WORK/update-wake2.txt"; then
    echo "a wake that is not due loaded a chart: it contacted the registry:"; grep "^chart: " "$WORK/update-wake2.txt" | head -3; fail=1
  fi
  last_notdue=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("lastCheck") or "")' "$update_state") || true
  [ "$last_notdue" = "$last_after" ] ||
    { echo "a wake that is not due moved lastCheck from ${last_after} to ${last_notdue}"; fail=1; }
  revision_after_wake2=$(revision)
  [ "$revision_after_wake2" = "$revision_before_wake" ] ||
    { echo "a wake that is not due moved the release to revision ${revision_after_wake2}"; fail=1; }

  # box status is the screen the four facts are read from: a header naming box's own
  # version, the box and the release, then one summary line with the guard, the
  # update, the next check and anything held.
  log "box status: the header and the summary, from the files box already wrote"
  status_out=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" --unit-dir "$units" 2>&1) || true
  echo "  ${status_out}"
  status_first=$(printf '%s\n' "$status_out" | sed -n 1p)
  status_summary=$(printf '%s\n' "$status_out" | sed -n 2p)
  case "$status_first" in
    "box ${CHART_VERSION} · "*) ;;
    *) echo "box status does not open with box's version, want 'box ${CHART_VERSION} · ': ${status_first}"; fail=1 ;;
  esac
  case "$status_first" in
    *"· s5n ${CHART_VERSION}") ;;
    *) echo "box status does not end its first line with the release it is on, want '· s5n ${CHART_VERSION}': ${status_first}"; fail=1 ;;
  esac
  case "$status_summary" in
    *"next check "*) ;;
    *) echo "box status does not say when box checks next: ${status_summary}"; fail=1 ;;
  esac
  case "$status_summary" in
    *"last update none"*) ;;
    *) echo "box status names a last update on a box that has never stepped: ${status_summary}"; fail=1 ;;
  esac
  case "$status_summary" in
    *"guard on ("*) echo "box status still prints the guard's networks: ${status_summary}"; fail=1 ;;
  esac
  # Every app is a row, ready ones included: the fresh box's qBittorrent is up, on
  # the image it runs in its own column.
  grep -qE '^· qbittorrent +[^ ]+ +ready ' <<<"$status_out" ||
    { echo "the apps block does not list qbittorrent on its image and ready:"; printf '%s\n' "$status_out" | grep -iE 'qbittorrent' | head -3; fail=1; }
  # No timer file where status looks is "timer not installed", before any clock time.
  status_none=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" --unit-dir "$WORK/no-units" 2>&1) || true
  echo "  ${status_none}"
  case "$status_none" in
    *"timer not installed"*) ;;
    *) echo "box status did not say the timer is not installed where no unit is"; fail=1 ;;
  esac

  # box logs reads an installed app's own log and refuses one this box does not have.
  log "box logs: an app's newest lines, and an unknown app"
  logs_code=0
  logs_out=$("$WORK/box" logs qbittorrent --lines 5 --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1) || logs_code=$?
  logs_lines=$(printf '%s\n' "$logs_out" | grep -c . || true)
  echo "  box logs qbittorrent exits ${logs_code}, ${logs_lines} line(s)"
  [ "$logs_code" = 0 ] || { echo "box logs qbittorrent failed:"; printf '%s\n' "$logs_out"; fail=1; }
  if [ "$logs_lines" -lt 1 ] || [ "$logs_lines" -gt 5 ]; then
    echo "box logs qbittorrent printed ${logs_lines} lines, want 1 to 5"; fail=1
  fi
  logs_unknown_code=0
  logs_unknown=$("$WORK/box" logs e2e-not-an-app --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1) || logs_unknown_code=$?
  echo "  box logs on an unknown app exits ${logs_unknown_code}"
  [ "$logs_unknown_code" = 1 ] ||
    { echo "box logs on an unknown app exited ${logs_unknown_code}, want 1"; fail=1; }
  case "$logs_unknown" in
    *qbittorrent*) ;;
    *) echo "box logs on an unknown app does not name an installed app: ${logs_unknown}"; fail=1 ;;
  esac

  # `update.timer: off` in root's file: the wake obeys it, and update.json's bytes are the proof.
  log "update.timer: off: the wake says so, exits 0, and writes nothing"
  sed -i 's/^  timer: on  /  timer: off /' "$conf"
  grep -q "^  timer: off " "$conf" || { echo "could not turn the timer off in ${conf}"; fail=1; }
  state_before_off=$(sha256sum "$update_state" | cut -d' ' -f1)
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/update-off.txt" 2>&1; then
    cat "$WORK/update-off.txt"
  else
    cat "$WORK/update-off.txt"; echo "a wake with the timer off exited non-zero"; fail=1
  fi
  grep -qxF "· updates        off       ${conf} says update.timer: off" "$WORK/update-off.txt" ||
    { echo "the switched-off wake did not say the one line naming the file:"; cat "$WORK/update-off.txt"; fail=1; }
  [ "$(sha256sum "$update_state" | cut -d' ' -f1)" = "$state_before_off" ] ||
    { echo "a wake with the timer off wrote update.json"; fail=1; }
  if grep -q "^chart: " "$WORK/update-off.txt"; then
    echo "a wake with the timer off contacted the registry"; fail=1
  fi
  status_off=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" --unit-dir "$units" 2>&1) || true
  echo "  ${status_off}"
  case "$(printf '%s\n' "$status_off" | sed -n 2p)" in
    *"   timer off") ;;
    *) echo "box status does not end its summary with 'timer off' while the file says off"; fail=1 ;;
  esac
  # Put the switch back: root's file is bootstrap's to leave alone.
  sed -i 's/^  timer: off /  timer: on  /' "$conf"
  grep -q "^  timer: on  " "$conf" || { echo "could not put the timer back on in ${conf}"; fail=1; }

  # ---- apply 3: one key edited -----------------------------------------------
  log "box apply: one edited value is diffed and applied"
  # A resources limit, not a claim size: kind's local-path class cannot resize a PVC, so
  # a size edit would fail inside the release. A limit is mutable and lands in the
  # workload spec, so this proves a real rollout too.
  # configure wrote every app's switch, so the file has sonarr's block already: the
  # limit goes under that key, never a second apps: section.
  python3 - "$WORK/values.yaml" <<'PY' || { echo "could not edit the values file"; fail=1; }
import re, sys
path = sys.argv[1]
text = open(path).read()
block = "    resources:\n      limits:\n        memory: 1Gi\n"
updated, count = re.subn(r"(?m)^  sonarr:\n", lambda m: m.group(0) + block, text)
if count != 1:
    sys.exit("the values file has %d sonarr blocks, want the one configure wrote" % count)
open(path, "w").write(updated)
PY
  if apply "$WORK/apply3.txt"; then
    cat "$WORK/apply3.txt"
  else
    cat "$WORK/apply3.txt"; fail=1
  fi
  grep -qF '+ apps.sonarr.resources.limits.memory: "1Gi"' "$WORK/apply3.txt" ||
    { echo "the diff did not name the edited key"; fail=1; }
  # The record carried the proof the first apply made.
  assert_no_netpol_proof "$WORK/apply3.txt"
  changes=$(grep -cE '^[+~] ' "$WORK/apply3.txt" || true)
  echo "changed keys printed: ${changes}"
  [ "$changes" = 1 ] || { echo "expected exactly one changed key, got ${changes}"; fail=1; }
  rev3=$(revision)
  echo "release revision ${rev3}"
  [ "$rev3" = "$((rev1 + 1))" ] || { echo "the edited apply did not create one new revision"; fail=1; }
  $HELM get values s5n -n "$NS" -o json |
    python3 -c 'import json,sys; d=json.load(sys.stdin); v=d["apps"]["sonarr"]["resources"]["limits"]["memory"]; print("release sonarr memory limit =", v); sys.exit(0 if v=="1Gi" else 1)' ||
    { echo "the release does not hold the edited value"; fail=1; }
  # The container spec carrying the new limit is the proof it reached the workload.
  local sonarr_memory
  if ! sonarr_memory=$($K -n "$NS" get statefulset sonarr -o jsonpath='{.spec.template.spec.containers[0].resources.limits.memory}') ||
    ! grep -qx '1Gi' <<<"$sonarr_memory"; then
    echo "sonarr's pod spec does not carry the new limit"
    fail=1
  fi

  # The other file must be untouched: the grant is root's and nothing changed.
  [ "$(sha256sum "$WORK/grant.yaml" | cut -d' ' -f1)" = "$grant_before" ] ||
    { echo "box rewrote the grant"; fail=1; }

  # ---- a host that has none of the three objects it needs ---------------------
  # The release renders a route on seerr.<domain> while nothing answers there, so the app
  # is unreachable and nothing says so (docs/box.md, "No run leaves an app host without
  # its listener"). The box is put in the state an install without Seerr leaves: the app
  # off, and the Certificate, both listeners and the login's access_control rule gone.
  # apply must write the rule too: a host with a listener and a Certificate but no rule
  # answers the login's default deny, a 403 nobody gets past.
  log "turning Seerr off, then removing everything root had written for its host"
  if "$WORK/box" remove seerr --yes --paths-in-node \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-off.txt" 2>&1; then
    cat "$WORK/apply-off.txt"
  else
    cat "$WORK/apply-off.txt"; fail=1
  fi
  seerr_label=${SEERR_HOST//./-}
  seerr_cert=s5n-tls-${seerr_label}
  $K -n s5n-gateway delete certificate "$seerr_cert" --ignore-not-found >/dev/null || fail=1
  # Both listeners, by index from the back so the earlier ones keep theirs.
  listener_patch=$(python3 - "$($K -n s5n-gateway get gateway s5n -o json)" "$seerr_label" <<'PY'
import json, sys
gateway = json.loads(sys.argv[1])
label = sys.argv[2]
gone = {"https-" + label, "http-" + label}
print(json.dumps([{"op": "remove", "path": "/spec/listeners/%d" % i}
                  for i, l in reversed(list(enumerate(gateway["spec"]["listeners"])))
                  if l["name"] in gone]))
PY
) || { echo "could not read the Gateway's listeners"; fail=1; }
  $K -n s5n-gateway patch gateway s5n --type=json -p "$listener_patch" >/dev/null ||
    { echo "could not remove ${SEERR_HOST}'s listeners"; fail=1; }
  if $K -n s5n-gateway get certificate "$seerr_cert" >/dev/null 2>&1; then
    echo "the Certificate ${seerr_cert} is still there"
    fail=1
  fi
  for gone in "https-${seerr_label}" "http-${seerr_label}"; do
    still=$($K -n s5n-gateway get gateway s5n \
      -o jsonpath="{.spec.listeners[?(@.name==\"${gone}\")].protocol}" 2>/dev/null || true)
    [ -z "$still" ] || { echo "the listener ${gone} is still on the Gateway"; fail=1; }
  done

  # The login's rule went with the app: root's apply renders the whole configuration
  # each run, so turning Seerr off removed its access_control rule -- which is what a box
  # installed without Seerr looks like, and box got it there, not this script.
  log "the apply that turned Seerr off also removed the login's rule for ${SEERR_HOST}"
  $K -n s5n-system rollout status deploy/authelia --timeout=180s >/dev/null ||
    { echo "the login did not come back on the rule-less configuration"; fail=1; }
  authelia_uid_before=$($K -n s5n-system get pod -l app.kubernetes.io/name=authelia -o jsonpath='{.items[0].metadata.uid}' || true)
  still_ruled=$($K -n s5n-system get cm s5n-authelia -o jsonpath='{.data.configuration\.yml}' | grep -cF "'${SEERR_HOST}'" || true)
  echo "  rules for ${SEERR_HOST} in the login's configuration: ${still_ruled}"
  [ "$still_ruled" = 0 ] || { echo "the login still has a rule for ${SEERR_HOST}"; fail=1; }

  # Turning the app back on is the user's, in their values.
  log "box install: an app host with none of its objects gets all three before the release moves"
  if "$WORK/box" install seerr --yes --paths-in-node \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-seerr.txt" 2>&1; then
    cat "$WORK/apply-seerr.txt"
  else
    cat "$WORK/apply-seerr.txt"; fail=1
  fi
  grep -qF "Certificate, listener and login rule for ${SEERR_HOST}" "$WORK/apply-seerr.txt" ||
    { echo "apply did not show the login rule it would write for ${SEERR_HOST}"; fail=1; }
  grep -qE "^  ✓ ${SEERR_HOST} +https \\(Let's Encrypt\\)" "$WORK/apply-seerr.txt" ||
    { echo "apply did not serve ${SEERR_HOST} from Let's Encrypt"; fail=1; }
  # The rule write is one row; the name itself is the run log's.
  grep -qE "^✓ login rules +written +1 host$" "$WORK/apply-seerr.txt" ||
    { echo "apply did not write the login's rule for ${SEERR_HOST}:";
      grep -E "login rules" "$WORK/apply-seerr.txt" | head -3; fail=1; }
  # The order is the promise: the host is served before the route that renders it moves.
  seerr_cert_line=$(grep -nE "^  ✓ ${SEERR_HOST} +https" "$WORK/apply-seerr.txt" | head -1 | cut -d: -f1 || true)
  seerr_rule_line=$(grep -nE "^✓ login rules +written" "$WORK/apply-seerr.txt" | head -1 | cut -d: -f1 || true)
  seerr_helm_line=$(grep -nE "^✓ s5n [0-9]" "$WORK/apply-seerr.txt" | head -1 | cut -d: -f1 || true)
  echo "  login rule at line ${seerr_rule_line}, certificate at line ${seerr_cert_line}, release at line ${seerr_helm_line}"
  if [ -z "$seerr_rule_line" ] || [ -z "$seerr_cert_line" ] || [ -z "$seerr_helm_line" ] ||
     [ "$seerr_rule_line" -ge "$seerr_helm_line" ] || [ "$seerr_cert_line" -ge "$seerr_helm_line" ]; then
    echo "the per-host step did not run before the release moved"
    fail=1
  fi
  seerr_port=$($K -n s5n-gateway get gateway s5n \
    -o jsonpath="{.spec.listeners[?(@.name==\"https-${seerr_label}\")].port}" 2>/dev/null || true)
  echo "  the listener https-${seerr_label} is on port ${seerr_port}"
  [ "$seerr_port" = 443 ] || { echo "apply did not add the HTTPS listener for ${SEERR_HOST}"; fail=1; }
  $K -n s5n-gateway wait --for=condition=Ready "certificate/${seerr_cert}" --timeout=180s ||
    { echo "the Certificate ${seerr_cert} never became Ready"; fail=1; }
  # The rule is in the file the login starts with, and the pod that is answering
  # is the one that read it: a pod left on the old hash would answer with the old
  # rules however right the ConfigMap looked.
  ruled_after=$($K -n s5n-system get cm s5n-authelia -o jsonpath='{.data.configuration\.yml}' | grep -cF -- "- domain: ['${SEERR_HOST}']" || true)
  echo "  rules for ${SEERR_HOST} in the login's configuration: ${ruled_after}"
  [ "$ruled_after" = 1 ] || { echo "the login has ${ruled_after} rules for ${SEERR_HOST}, want one"; fail=1; }
  config_hash=$($K -n s5n-system get cm s5n-authelia -o jsonpath='{.data.configuration\.yml}' | sha256sum | cut -d' ' -f1)
  pod_hash=$($K -n s5n-system get deploy authelia -o jsonpath='{.spec.template.metadata.annotations.s5n\.io/config-hash}' || true)
  echo "  configuration hash ${config_hash}, the login's pod template has ${pod_hash}"
  [ "$pod_hash" = "$config_hash" ] || { echo "the login's pod template hash is not its configuration's: the rule is written but not read"; fail=1; }
  authelia_uid_after=$($K -n s5n-system get pod -l app.kubernetes.io/name=authelia -o jsonpath='{.items[0].metadata.uid}' || true)
  if [ -z "$authelia_uid_after" ] || [ "$authelia_uid_after" = "$authelia_uid_before" ]; then
    echo "the login's pod did not restart onto its new configuration"; fail=1
  fi
  # And the app answers through Envoy by Host: the route the release rendered is
  # now attached to a listener that serves the name, behind a login that admits
  # it. Before the rule this was a 403 from the login, which is the whole bug.
  seerr_code=$(curl -sS -L -o "$WORK/seerr-again.html" -w '%{http_code}' \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  GET https://${SEERR_HOST}/ after the apply: ${seerr_code}"
  [ "$seerr_code" = 200 ] || { echo "the app host did not answer after apply served it: ${seerr_code}"; fail=1; }
  grep -qi '<!doctype html' "$WORK/seerr-again.html" || { echo "the app host served no HTML after apply"; fail=1; }

  # ---- qui and autobrr: one account, and what the Job did with it -----------
  # Both apps keep their own user table and mint an API key only for a session,
  # so the chart generates a password in the release Secret and each app's configure
  # container writes it into the app on every start. The receipt says the Job
  # signed in; these assertions ask the apps. Reading them needs the Secret's
  # The Secret's password is also the proof that the local account and the edge's OIDC
  # provider coexist: the person signs in through the provider, the Job through the account.
  log "qui and autobrr: the account the chart owns, read back through both APIs"
  read -r QUI_URL QUI_BASE QUI_USER AUTOBRR_URL AUTOBRR_BASE AUTOBRR_USER QBIT_URL <<<"$(
    $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' |
      python3 -c 'import json, sys
cfg = json.load(sys.stdin)
print(cfg["qui"]["url"], cfg["qui"]["urlBase"], cfg["qui"]["username"],
      cfg["autobrr"]["url"], cfg["autobrr"]["urlBase"], cfg["autobrr"]["username"],
      cfg["qbittorrent"]["url"])' 2>/dev/null || true)"
  if [ -z "$QUI_USER" ] || [ -z "$AUTOBRR_USER" ]; then
    echo "the wiring config names no qui/autobrr account: the render did not reach the Job"; fail=1
  fi
  QUI_PASSWORD=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.qui-password}' 2>/dev/null | base64 -d || true)
  AUTOBRR_PASSWORD=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.autobrr-password}' 2>/dev/null | base64 -d || true)
  QBIT_PASSWORD=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.qbittorrent-password}' 2>/dev/null | base64 -d || true)
  if [ "${#QUI_PASSWORD}" -lt 8 ] || [ -z "$AUTOBRR_PASSWORD" ]; then
    echo "the release Secret carries no account passwords"; fail=1
  fi
  echo "  account ${QUI_USER} (${#QUI_PASSWORD} char password), qui ${QUI_URL}${QUI_BASE}, autobrr ${AUTOBRR_URL}${AUTOBRR_BASE}"

  # owned_ids: the ids are the whole identity, so a duplicate shows up here.
  owned_ids() {
    $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.owned\.json}' |
      python3 -c 'import json, sys
rec = json.load(sys.stdin)
print("qui=%s" % rec["qui"]["instance"],
      " ".join("%s=%s" % (k, v) for k, v in sorted(rec["autobrr"]["clients"].items())),
      "pbh=%s" % (rec.get("pbh") or {}).get("downloader", ""))' 2>/dev/null || true
  }
  ids_before=$(owned_ids)
  echo "  owned.json: ${ids_before:-none}"
  case "$ids_before" in
    qui=0* | "" | *"=0"*) echo "owned.json records no qui instance or autobrr client: ${ids_before}"; fail=1 ;;
  esac
  case "$ids_before" in
    *"pbh=qbittorrent"*) ;;
    *) echo "owned.json records no PeerBanHelper downloader: ${ids_before}"; fail=1 ;;
  esac

  # A second run must change nothing and keep the ids -- which is also the proof that
  # neither app grew a duplicate row (qui has no uniqueness on name or host, autobrr none
  # on name).
  rerun_wiring "$WORK/rerun-quiet.txt" || fail=1
  created=$(status_field 'd["writes"]["created"]' 2>/dev/null || echo missing)
  updated=$(status_field 'd["writes"]["updated"]' 2>/dev/null || echo missing)
  ids_after=$(owned_ids)
  echo "  second run: ${created} created, ${updated} updated; ids ${ids_before} -> ${ids_after}"
  if [ "$created" != 0 ] || [ "$updated" != 0 ]; then
    echo "an unchanged release wrote ${created} created / ${updated} updated"; fail=1
  fi
  [ "$ids_before" = "$ids_after" ] || { echo "the second run recorded different ids"; fail=1; }

  # ---- Seerr's row: the address it names, and the Arrs that wait for a sign-in -----
  # Seerr's bundle loads its assets from the site root, so the chart serves it at
  # seerr.<domain> with a listener of its own, and the row asking a human to sign in has
  # to name that address. No fixture can sign in to Plex, so the release's Arr servers
  # wait for that sign-in: the Job writes them after it, not the person.
  log "Seerr's rows: the address they name, and the Arrs waiting for the sign-in"
  seerr_row=$(status_field "[s['result'] for s in d['steps'] if s['name']=='seerr/plex'][0]" 2>/dev/null || true)
  seerr_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='seerr/plex'][0]" 2>/dev/null || true)
  echo "  receipt: seerr/plex ${seerr_row:-missing} (${seerr_detail:-no detail})"
  [ "$seerr_row" = pending ] ||
    { echo "the receipt's seerr/plex is ${seerr_row:-missing}, want pending: nothing has signed in to this Seerr"; fail=1; }
  [ "$seerr_detail" = "Seerr has no admin account yet: sign in once at ${SEERR_HOST} with Plex; the first account to sign in becomes Seerr's admin" ] ||
    { echo "the receipt's seerr/plex says ${seerr_detail:-nothing}, want the row that names ${SEERR_HOST}"; fail=1; }
  for arr in sonarr radarr; do
    arr_row=$(status_field "[s['result'] for s in d['steps'] if s['name']=='seerr/${arr}'][0]" 2>/dev/null || true)
    arr_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='seerr/${arr}'][0]" 2>/dev/null || true)
    echo "  receipt: seerr/${arr} ${arr_row:-missing} (${arr_detail:-no detail})"
    [ "$arr_row" = pending ] ||
      { echo "seerr/${arr} is ${arr_row:-missing}, want pending until the sign-in"; fail=1; }
    [ "$arr_detail" = "Seerr has no admin account yet, so the Job cannot write its ${arr^} server: sign in once at ${SEERR_HOST} with Plex; the Job writes it after the first sign-in" ] ||
      { echo "seerr/${arr} says ${arr_detail:-nothing}, want the sign-in that clears it"; fail=1; }
  done

  # ---- what qui holds, through its API ---------------------------------------
  port_forward qui-0 7476 || fail=1
  qui_session "$QUI_BASE"
  echo "  qui: POST ${QUI_BASE}/api/auth/login with the Secret's password: ${QUI_LOGIN_CODE}"
  [ "$QUI_LOGIN_CODE" = 200 ] || { echo "qui refused the account the chart owns: ${QUI_LOGIN_BODY}"; fail=1; }
  curl -sS -H "Cookie: ${QUI_COOKIE}" "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/instances/" >"$WORK/qui-instances.json" 2>/dev/null || true
  qui_id=$(python3 -c 'import json, sys
try:
    rows = json.load(open(sys.argv[1]))
except Exception:
    rows = []
print(rows[0]["id"] if len(rows) == 1 else "")' "$WORK/qui-instances.json" 2>/dev/null || true)
  qui_test=$(curl -sS -X POST -H "Cookie: ${QUI_COOKIE}" -H 'X-Requested-With: XMLHttpRequest' \
    "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/instances/${qui_id}/test" 2>/dev/null || true)
  port_forward_stop
  echo "  qui instance ${qui_id:-none}, test: ${qui_test:-no answer}"
  python3 - "$WORK/qui-instances.json" "$QBIT_URL" "$qui_test" <<'PY' || fail=1
import json, sys
rows = json.load(open(sys.argv[1], encoding="utf-8"))
want_host, test_body = sys.argv[2], sys.argv[3]
if len(rows) != 1:
    print("  qui holds %d instances, want exactly 1" % len(rows))
    sys.exit(1)
row = rows[0]
print("  qui instance: %s -> %s (local filesystem access %s)" %
      (row.get("name"), row.get("host"), row.get("hasLocalFilesystemAccess")))
ok = True
if row.get("host") != want_host:
    print("  the instance points at %r, want qBittorrent's %r" % (row.get("host"), want_host))
    ok = False
if not row.get("hasLocalFilesystemAccess"):
    print("  the instance has no local filesystem access: /data is the same mount in both apps")
    ok = False
# qBittorrent skips its login for the release's addresses, so the instance carries no credential.
if row.get("username") or row.get("password"):
    print("  the instance holds a qBittorrent credential (%r/%r): none should"
          % (row.get("username"), row.get("password")))
    ok = False
try:
    tested = json.loads(test_body)
except Exception:
    tested = {}
if not tested.get("connected"):
    print("  qui's own test does not report a connection: %r" % (test_body,))
    ok = False
sys.exit(0 if ok else 1)
PY

  # ---- qui's Arr instances ---------------------------------------------------
  # qui resolves a title to an ID through a registered Sonarr or Radarr, so the Job
  # writes one row per Arr instance: its address with the URL base, its key, enabled.
  # qui's test is an Arr API call from its pod, so it also proves the catalog's `calls`
  # and the callee's ingress agree.
  port_forward qui-0 7476 || fail=1
  qui_session "$QUI_BASE"
  curl -sS -H "Cookie: ${QUI_COOKIE}" "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/arr/instances" >"$WORK/qui-arr-instances.json" 2>/dev/null || true
  QUI_ARR_PORTS=()
  for instance in $($K -n "$NS" get statefulset -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2>/dev/null |
      grep -E '^(sonarr|radarr)(-4k)?$' | sort || true); do
    QUI_ARR_PORTS+=("${instance}=$(release_port "$instance")")
  done
  [ "${#QUI_ARR_PORTS[@]}" -gt 0 ] || { echo "the release runs no Sonarr or Radarr to register in qui"; fail=1; }
  echo "  qui: Arr rows for ${QUI_ARR_PORTS[*]}"
  python3 - "$WORK/qui-arr-instances.json" "http://127.0.0.1:${PF_PORT}${QUI_BASE}" "$QUI_COOKIE" \
    "${QUI_ARR_PORTS[@]}" <<'PY' || fail=1
import json, sys, urllib.error, urllib.request

path, base, cookie, *specs = sys.argv[1:]
ports = dict(spec.split("=", 1) for spec in specs)
rows = json.load(open(path, encoding="utf-8"))
problems = []
if len(rows) != len(ports):
    problems.append("qui holds %d Arr instances for %d Arrs on the box: %s"
                    % (len(rows), len(ports), [r.get("base_url") for r in rows]))
for instance, port in sorted(ports.items()):
    want = "http://%s:%s/%s" % (instance, port, instance)
    match = [r for r in rows if r.get("base_url") == want]
    if not match:
        problems.append("%s: no row at %s" % (instance, want))
        continue
    row = match[0]
    if row.get("name") != instance:
        problems.append("%s: the row is named %r" % (instance, row.get("name")))
    if not row.get("enabled"):
        problems.append("%s: the row is disabled, so qui never looks anything up with it" % instance)
    request = urllib.request.Request(
        "%s/api/arr/instances/%d/test" % (base, row["id"]),
        data=b"", method="POST",
        headers={"Cookie": cookie, "X-Requested-With": "XMLHttpRequest"})
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            tested = json.loads(response.read() or b"{}")
    except urllib.error.HTTPError as err:
        problems.append("%s: qui's test answered %d: %s" % (instance, err.code, err.read()[:200]))
        continue
    print("  qui Arr %s -> %s (id %s), test: %s" % (instance, want, row["id"], tested))
    if not tested.get("success"):
        problems.append("%s: qui cannot reach it: %s" % (instance, tested.get("error")))
if problems:
    print("\n".join("  " + problem for problem in problems))
    sys.exit(1)
PY
  port_forward_stop

  # ---- what autobrr holds, through its API -----------------------------------
  port_forward autobrr-0 7474 || fail=1
  autobrr_session "$AUTOBRR_BASE" "$WORK/autobrr-live.jar"
  echo "  autobrr: POST ${AUTOBRR_BASE}/api/auth/login with the Secret's password: ${AUTOBRR_LOGIN_CODE}"
  [ "$AUTOBRR_LOGIN_CODE" = 204 ] || { echo "autobrr refused the account the chart owns (${AUTOBRR_LOGIN_CODE})"; fail=1; }
  curl -sS -b "$WORK/autobrr-live.jar" "http://127.0.0.1:${PF_PORT}${AUTOBRR_BASE}/api/downloaders" >"$WORK/autobrr-downloaders.json" 2>/dev/null || true
  autobrr_test=$(curl -sS -o /dev/null -w '%{http_code}' -b "$WORK/autobrr-live.jar" \
    -X POST "http://127.0.0.1:${PF_PORT}${AUTOBRR_BASE}/api/downloaders/test" \
    -H 'Content-Type: application/json' \
    --data "{\"name\":\"qBittorrent\",\"type\":\"QBITTORRENT\",\"enabled\":true,\"host\":\"${QBIT_URL}\",\"username\":\"\",\"password\":\"\",\"settings\":{\"rules\":{\"enabled\":false}}}" 2>/dev/null || true)
  port_forward_stop
  echo "  autobrr's qBittorrent client test: ${autobrr_test}"
  [ "$autobrr_test" = 204 ] || { echo "autobrr could not reach qBittorrent with the client the Job registers (${autobrr_test})"; fail=1; }
  python3 - "$WORK/autobrr-downloaders.json" "$QBIT_URL" \
    "$($K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}')" <<'PY' || fail=1
import json, sys
rows = json.load(open(sys.argv[1], encoding="utf-8"))
qbit_url = sys.argv[2]
# Every enabled Arr instance is one client, its host the address the Arr answers on.
cfg = json.loads(sys.argv[3])
want = {i["name"]: i["url"].rstrip("/") + i["urlBase"] for i in cfg["instances"]}
by_name = {}
for row in rows:
    by_name.setdefault(row.get("name"), []).append(row)
print("  autobrr holds: %s" % ", ".join("%s(%s)" % (r["name"], r["type"]) for r in rows))
ok = True
qbit = [r for r in rows if r.get("type") == "QBITTORRENT"]
if len(qbit) != 1:
    print("  autobrr holds %d qBittorrent clients, want 1" % len(qbit))
    ok = False
elif qbit[0].get("host") != qbit_url:
    print("  the qBittorrent client dials %r, want %r" % (qbit[0].get("host"), qbit_url))
    ok = False
if qbit and qbit[0].get("username"):
    print("  the qBittorrent client holds username %r: qBittorrent needs none" % qbit[0].get("username"))
    ok = False
if len(rows) != len(want) + 1:
    print("  autobrr holds %d clients, want %d (qBittorrent + one per Arr)" % (len(rows), len(want) + 1))
    ok = False
for name in want:
    if len(by_name.get(name, [])) != 1:
        print("  autobrr holds %d clients named %s, want 1" % (len(by_name.get(name, [])), name))
        ok = False
for name, host in want.items():
    if not any(r.get("name") == name and r.get("host") == host for r in rows):
        print("  no client for %s dials %r: the Arr's base path is part of the host" % (name, host))
        ok = False
sys.exit(0 if ok else 1)
PY

  # ---- API keys reach qui and autobrr without the portal ---------------------
  # Real keys are minted through each app's own session and used through the Gateway
  # with no cookie; the auth routes stay behind the login and path variants reach no
  # login unauthenticated.
  log "API keys: qui and autobrr answer through the Gateway with no portal session"
  assert_api_keys "$gw_addr" "$WORK/pebble-root.pem"

  # ---- rotating the qBittorrent password: nothing else holds it -------------
  # The credential is sealed into qBittorrent.conf and given to no app, so a rotation is
  # qBittorrent's alone: its init container re-seals the Secret's value at the next start
  # and the Job -- which reads no password -- rewrites nothing. No app has to be stopped,
  # since nothing polls with a stale password.
  log "rotating the qBittorrent password: nothing but qBittorrent itself holds it"
  QBIT_PASSWORD=$(openssl rand -hex 12)
  $K -n "$NS" patch secret s5n-keys --type=merge \
    -p "{\"data\":{\"qbittorrent-password\":\"$(printf '%s' "$QBIT_PASSWORD" | base64 -w0)\"}}" >/dev/null ||
    { echo "could not rotate the qBittorrent password in the release Secret"; fail=1; }
  $K -n "$NS" rollout restart statefulset/qbittorrent >/dev/null
  $K -n "$NS" rollout status statefulset/qbittorrent --timeout=300s >/dev/null ||
    { echo "qBittorrent did not come back on the rotated password"; fail=1; }
  # The init container carried the new value into the file and the login endpoint proves it took.
  port_forward qbittorrent-0 8080 || fail=1
  : >"$WORK/qbt-rotated.jar"
  rotated_login=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 15 -c "$WORK/qbt-rotated.jar" \
    --data-urlencode "username=admin" --data-urlencode "password=${QBIT_PASSWORD}" \
    "http://127.0.0.1:${PF_PORT}/api/v2/auth/login" 2>/dev/null || true)
  port_forward_stop
  case "$rotated_login" in
    2??) ;;
    *) echo "qBittorrent refused the rotated password (${rotated_login:-no answer}): the init container did not seal the Secret's new value"; fail=1 ;;
  esac

  rerun_wiring "$WORK/rerun-rotate.txt" || fail=1
  created=$(status_field 'd["writes"]["created"]' 2>/dev/null || echo missing)
  updated=$(status_field 'd["writes"]["updated"]' 2>/dev/null || echo missing)
  echo "  after the rotation: ${created} created, ${updated} updated"
  if [ "$created" != 0 ] || [ "$updated" != 0 ]; then
    echo "the rotation wrote ${created} created / ${updated} updated: something still holds the qBittorrent password"; fail=1
  fi
  for step in qui/instance autobrr/downloader/qbittorrent pbh/downloader/qbittorrent sonarr/downloadclient radarr/downloadclient lidarr/downloadclient prowlarr/downloadclient; do
    detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='$step'][0]" 2>/dev/null || echo missing)
    echo "  ${step}: ${detail}"
    [ "$detail" = unchanged ] || { echo "${step} changed after a qBittorrent password rotation: it holds a copy"; fail=1; }
  done

  # Every caller still reaches qBittorrent with the credential it stored (none).
  port_forward qui-0 7476 || fail=1
  qui_session "$QUI_BASE"
  curl -sS -H "Cookie: ${QUI_COOKIE}" "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/instances/" >"$WORK/qui-instances-rotated.json" 2>/dev/null || true
  qui_id=$(python3 -c 'import json, sys
rows = json.load(open(sys.argv[1]))
print(rows[0]["id"] if len(rows) == 1 else "")' "$WORK/qui-instances-rotated.json" 2>/dev/null || true)
  qui_test=$(curl -sS -X POST -H "Cookie: ${QUI_COOKIE}" -H 'X-Requested-With: XMLHttpRequest' \
    "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/instances/${qui_id}/test" 2>/dev/null || true)
  port_forward_stop
  case "$qui_test" in
    *'"connected":true'*) echo "  qui still reaches qBittorrent on the rotated password: ok" ;;
    *) echo "qui lost qBittorrent on the rotated password: ${qui_test}"; fail=1 ;;
  esac

  port_forward autobrr-0 7474 || fail=1
  autobrr_session "$AUTOBRR_BASE" "$WORK/autobrr-rotated.jar"
  autobrr_test=$(curl -sS -o /dev/null -w '%{http_code}' -b "$WORK/autobrr-rotated.jar" \
    -X POST "http://127.0.0.1:${PF_PORT}${AUTOBRR_BASE}/api/downloaders/test" \
    -H 'Content-Type: application/json' \
    --data "{\"name\":\"qBittorrent\",\"type\":\"QBITTORRENT\",\"enabled\":true,\"host\":\"${QBIT_URL}\",\"username\":\"\",\"password\":\"\",\"settings\":{\"rules\":{\"enabled\":false}}}" 2>/dev/null || true)
  port_forward_stop
  echo "  autobrr's qBittorrent client on the rotated password: ${autobrr_test}"
  [ "$autobrr_test" = 204 ] || { echo "autobrr lost qBittorrent on the rotated password (${autobrr_test})"; fail=1; }

  # The Arrs' clients are fetched empty, and Sonarr's own test decides whether qBittorrent accepts.
  sonarr_key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.sonarr-apikey}' 2>/dev/null | base64 -d || true)
  [ -n "$sonarr_key" ] || { echo "the release Secret has no sonarr API key"; fail=1; }
  $K -n "$NS" exec sonarr-0 -- curl -s -H "X-Api-Key: ${sonarr_key}" \
    "http://localhost:8989/sonarr/api/v3/downloadclient" >"$WORK/sonarr-clients-rotated.json" 2>/dev/null || true
  if python3 - "$WORK/sonarr-clients-rotated.json" >"$WORK/sonarr-client-test.json" <<'PYSONARR'
import json, sys
clients = json.load(open(sys.argv[1], encoding="utf-8"))
qbit = [c for c in clients if str(c.get("implementation", "")).lower() == "qbittorrent"]
if len(qbit) != 1:
    sys.exit("sonarr holds %d qBittorrent clients, want 1" % len(qbit))
body = qbit[0]
fields = {f.get("name"): f.get("value") for f in body.get("fields") or []}
if fields.get("username") or fields.get("password"):
    sys.exit("sonarr's download client still holds a credential (%r/%r)"
             % (fields.get("username"), fields.get("password")))
print(json.dumps(body))
PYSONARR
  then
    sonarr_test=$($K -n "$NS" exec -i sonarr-0 -- curl -s -o /dev/null -w '%{http_code}' \
      -X POST -H "X-Api-Key: ${sonarr_key}" -H 'Content-Type: application/json' \
      --data-binary @- "http://localhost:8989/sonarr/api/v3/downloadclient/test" \
      2>/dev/null <"$WORK/sonarr-client-test.json" || true)
    echo "  sonarr's qBittorrent client on the rotated password: ${sonarr_test}"
    case "$sonarr_test" in
      200 | 201 | 204) ;;
      *) echo "sonarr could not reach qBittorrent with the client the Job wrote (${sonarr_test})"; fail=1 ;;
    esac
  else
    echo "could not read Sonarr's download clients back: $(head -c 300 "$WORK/sonarr-clients-rotated.json" 2>/dev/null)"
    fail=1
  fi

  # autobrr's init container on a restart: a second create-user fails with the one
  # message that means "already there", which is why the script matches that sentence
  # rather than ignoring the exit code; the password is set again after it.
  $K -n "$NS" rollout restart statefulset/autobrr >/dev/null
  $K -n "$NS" rollout status statefulset/autobrr --timeout=300s >/dev/null 2>&1 ||
    { echo "autobrr did not come back after its restart"; fail=1; }
  autobrr_init=$($K -n "$NS" logs autobrr-0 -c account 2>/dev/null || true)
  echo "  autobrr's init container: $(printf '%s' "$autobrr_init" | tr '\n' ' ' | cut -c1-220)"
  case "$autobrr_init" in
    *"account already exists (autobrrctl: only 1 user account is supported)"*) ;;
    *) echo "autobrr's init container did not meet the existing account as expected"; fail=1 ;;
  esac
  case "$autobrr_init" in
    *"successfully updated password for user"*) ;;
    *) echo "autobrr's init container did not set the Secret's password again"; fail=1 ;;
  esac

  # ---- a password changed inside qui ----------------------------------------
  # An operator can change the account there, and the Job then cannot sign in until the
  # pod restarts and the init container writes the Secret's password back; the receipt
  # must say that and name the command.
  log "a password changed inside qui is reported, and a restart puts it back"
  port_forward qui-0 7476 || fail=1
  qui_session "$QUI_BASE"
  [ "$QUI_LOGIN_CODE" = 200 ] || { echo "qui refused the Secret's password before the change (${QUI_LOGIN_CODE})"; fail=1; }
  QUI_INSIDE_PASSWORD="inside-$(openssl rand -hex 8)"
  change_code=$(qui_change_password "$QUI_BASE" "$QUI_PASSWORD" "$QUI_INSIDE_PASSWORD")
  echo "  changed qui's password through its API: ${change_code} $(head -c 120 "$WORK/qui-change.json" 2>/dev/null)"
  # The change took and the Secret's password no longer opens a session.
  qui_session "$QUI_BASE"
  echo "  the Secret's password after the change: ${QUI_LOGIN_CODE} ${QUI_LOGIN_BODY}"
  port_forward_stop
  [ "$change_code" = 200 ] || { echo "qui refused the password change (${change_code})"; fail=1; }
  [ "$QUI_LOGIN_CODE" = 401 ] || { echo "the Secret's password still opens a session after the change (${QUI_LOGIN_CODE})"; fail=1; }

  rerun_wiring "$WORK/rerun-changed.txt" || fail=1
  login_result=$(status_field "[s['result'] for s in d['steps'] if s['name']=='qui/login'][0]" 2>/dev/null || echo missing)
  login_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='qui/login'][0]" 2>/dev/null || echo missing)
  echo "  qui/login: ${login_result}: ${login_detail}"
  [ "$login_result" = failed ] ||
    { echo "the Job signed in although the password was changed inside qui"; fail=1; }
  case "$login_detail" in
    *"changed inside the app"*"kubectl rollout restart statefulset/qui"*) ;;
    *) echo "the receipt does not name the cause and the fix: ${login_detail}"; fail=1 ;;
  esac

  $K -n "$NS" rollout restart statefulset/qui >/dev/null
  $K -n "$NS" rollout status statefulset/qui --timeout=300s >/dev/null ||
    { echo "qui did not come back after the restart"; fail=1; }
  # On a re-run the init container says the account exists and the password was set again.
  qui_init=$($K -n "$NS" logs qui-0 -c account 2>/dev/null || true)
  echo "  qui's init container: $(printf '%s' "$qui_init" | tr '\n' ' ' | cut -c1-220)"
  case "$qui_init" in
    *"User account already exists"*) ;;
    *) echo "qui's init container did not report the account already existing"; fail=1 ;;
  esac
  case "$qui_init" in
    *"Password changed successfully for user '${QUI_USER}'"*) ;;
    *) echo "qui's init container did not set the Secret's password again"; fail=1 ;;
  esac
  rerun_wiring "$WORK/rerun-restored.txt" || fail=1
  for step in qui/login qui/instance; do
    res=$(status_field "[s['result'] for s in d['steps'] if s['name']=='$step'][0]" 2>/dev/null || echo missing)
    echo "  ${step} after the restart: ${res}"
    [ "$res" = ok ] || { echo "${step} is ${res} after the restart that put the Secret's password back"; fail=1; }
  done
  port_forward qui-0 7476 || fail=1
  qui_session "$QUI_BASE"
  echo "  qui after the restart: POST login with the Secret's password: ${QUI_LOGIN_CODE}"
  port_forward_stop
  [ "$QUI_LOGIN_CODE" = 200 ] ||
    { echo "the account did not come back to the Secret's password (${QUI_LOGIN_CODE})"; fail=1; }

  # ---- autobrr's onboarding endpoint ----------------------------------------
  # It was open while autobrr's user table was empty, which is how a stranger could
  # take the app over; the init container's account closes it. Asked through the
  # Gateway with the edge's session, the only way in for a person.
  log "autobrr's onboarding endpoint is refused now that the account exists"
  portal_login "$WORK/edge-onboard-jar" "$LOGIN" "$AUTHELIA_PASSWORD" "https://${DOMAIN}/autobrr/" "$gw_addr" "$WORK/pebble-root.pem"
  # shellcheck disable=SC2153 # set by hack/e2e-box.sh before this file runs
  echo "  portal sign-in for the request: ${PORTAL_CODE}"
  [ "$PORTAL_CODE" = 200 ] || { echo "the portal refused the box's own account (${PORTAL_CODE})"; fail=1; }
  onboard_code=$(curl -sS -o "$WORK/onboard.json" -w '%{http_code}' -b "$WORK/edge-onboard-jar" \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    -X POST "https://${DOMAIN}/autobrr/api/auth/onboard" -H 'Content-Type: application/json' \
    --data '{"username":"intruder","password":"intruder-pass-123"}' 2>/dev/null || true)
  echo "  POST /autobrr/api/auth/onboard with the edge session: ${onboard_code} $(head -c 160 "$WORK/onboard.json" 2>/dev/null)"
  [ "$onboard_code" = 503 ] ||
    { echo "autobrr's onboarding endpoint answered ${onboard_code}: the account that closes it is missing"; fail=1; }
  grep -q 'onboarding unavailable' "$WORK/onboard.json" ||
    { echo "the refusal is not autobrr's own onboarding one"; fail=1; }

  # ---- FileBrowser waits for the login instead of crash-looping ---------------
  # FileBrowser exits on a provider that will not answer at start. The login may keep its
  # sessions in memory, so this comes after the scenario's last signed-in jar, and both
  # workloads are put back on every path.
  log "the login gone: FileBrowser's pod waits in wait-for-login and its app never restarts"
  authelia_replicas=$($K -n s5n-system get deploy authelia -o jsonpath='{.spec.replicas}' || true)
  $K -n s5n-system scale deploy/authelia --replicas=0 >/dev/null || fail=1
  authelia_pods=still
  for _ in $(seq 1 60); do
    authelia_pods=$($K -n s5n-system get pods -l app.kubernetes.io/name=authelia -o name 2>/dev/null || true)
    [ -z "$authelia_pods" ] && break
    sleep 1
  done
  echo "  the login at 0 replicas: pods '${authelia_pods}'"
  [ -z "$authelia_pods" ] || { echo "the login's pod is still there after scaling it to 0: ${authelia_pods}"; fail=1; }
  $K -n "$NS" delete pod filebrowser-0 --wait=false >/dev/null 2>&1 || fail=1
  wait_state=absent
  for _ in $(seq 1 120); do
    wait_state=$($K -n "$NS" get pod filebrowser-0 \
      -o jsonpath='{.status.initContainerStatuses[?(@.name=="wait-for-login")].state}' 2>/dev/null || true)
    case "$wait_state" in *running*) break ;; esac
    sleep 1
  done
  echo "  filebrowser-0's wait-for-login: ${wait_state:-absent}"
  case "$wait_state" in
    *running*) ;;
    *) echo "FileBrowser's pod is not waiting in wait-for-login with the login gone"; fail=1 ;;
  esac
  fb_restarts=$($K -n "$NS" get pod filebrowser-0 \
    -o jsonpath='{.status.containerStatuses[?(@.name=="filebrowser")].restartCount}' 2>/dev/null || true)
  fb_started=$($K -n "$NS" get pod filebrowser-0 \
    -o jsonpath='{.status.containerStatuses[?(@.name=="filebrowser")].started}' 2>/dev/null || true)
  echo "  its app container: '${fb_restarts}' restarts, started '${fb_started}'"
  [ "${fb_restarts:-unset}" = 0 ] ||
    { echo "FileBrowser restarted ${fb_restarts:-once} with the login gone: the wait is not holding it"; fail=1; }
  [ "${fb_started:-unset}" = false ] || { echo "FileBrowser started before the login answered"; fail=1; }
  # box status is the screen that has to explain the wait to a person; it exits 1 here, since
  # a waiting app is a problem.
  status_wait=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" --unit-dir "$units" 2>&1) || true
  echo "  box status with the login gone: ${status_wait}"
  case "$status_wait" in
    *"not ready: waiting for the login"*) ;;
    *) echo "box status does not say FileBrowser waits for the login"; fail=1 ;;
  esac
  $K -n s5n-system scale deploy/authelia --replicas="${authelia_replicas:-1}" >/dev/null || fail=1
  $K -n s5n-system rollout status deploy/authelia --timeout=300s >/dev/null ||
    { echo "the login did not come back after being scaled to 0"; fail=1; }
  $K -n "$NS" rollout status statefulset/filebrowser --timeout=600s >/dev/null ||
    { echo "FileBrowser did not become ready once the login answered again"; fail=1; }
  fb_restarts_after=$($K -n "$NS" get pod filebrowser-0 \
    -o jsonpath='{.status.containerStatuses[?(@.name=="filebrowser")].restartCount}' 2>/dev/null || true)
  echo "  FileBrowser ready again: its app container has '${fb_restarts_after}' restarts"
  [ "${fb_restarts_after:-unset}" = 0 ] ||
    { echo "FileBrowser restarted ${fb_restarts_after:-once} on the way back: the wait did not hold it"; fail=1; }

  # ---- the host guard, written for real in the node ---------------------------
  # box_root runs in this host's network namespace, so every other call here is
  # plan-only: a real write would filter the machine running the test. This is the
  # one real write, inside the kind node's namespaces, where the table belongs to
  # the cluster's own "host" and goes away with the cluster.
  log "the host guard: written in the node, proved, unloaded, loaded, and refused"
  if ! node_chart_serving; then
    echo "could not serve the chart to a box inside the node"; fail=1; return 0
  fi
  # The record names this file. The node's own address answers from the node and
  # from this host; the node's hostname answers only inside the node.
  node_addr=$($K get node -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
  [ -n "$node_addr" ] || { echo "the node reports no address to reach the API on"; fail=1; return 0; }
  # shellcheck disable=SC2153 # set by hack/e2e-box.sh before this file runs
  $KIND get kubeconfig --name "$CLUSTER" >"$WORK/kubeconfig" ||
    { echo "could not write the kubeconfig the node reaches"; fail=1; return 0; }
  sed -i "s#https://127\.0\.0\.1:[0-9]\+#https://${node_addr}:6443#" "$WORK/kubeconfig"
  grep -qF "server: https://${node_addr}:6443" "$WORK/kubeconfig" ||
    { echo "the kubeconfig does not name the node's own address"; fail=1; return 0; }
  echo "  box reaches the API at https://${node_addr}:6443, from this host and from the node"
  guard_node="${CLUSTER}-control-plane"

  # The two answers a person checks after touching the packet filter: unchanged.
  login_before=$(https_get "$gw_addr" /auth/ "$WORK/pebble-root.pem")
  app_before=$(https_get "$gw_addr" /sonarr/ping "$WORK/pebble-root.pem")
  if [ "$login_before" != 200 ] || [ "$app_before" != 200 ]; then
    echo "the Gateway answered the login ${login_before} and an app ${app_before} before the guard"; fail=1
  fi

  guard_code=0
  node_bootstrap "$guard_node" box_node_root "$WORK/guard-live.txt" || guard_code=$?
  cat "$WORK/guard-live.txt"
  [ "$guard_code" = 0 ] || { echo "box bootstrap with the host guard live exited ${guard_code}"; fail=1; }
  # The proof is a detail line, which is the run log's (say.Plain.Detail).
  guard_log=$(box_log bootstrap)
  [ -n "$guard_log" ] || { echo "the guard run wrote no log under ${BOX_LOG_DIR}"; fail=1; }
  if [ -n "$guard_log" ]; then
    grep -qE 'the host guard answers: root reaches .+, uid 65534 is refused' "$guard_log" ||
      { echo "the guard's proof did not hold: $(grep -i 'host guard' "$guard_log" | tail -2)"; fail=1; }
  fi
  if grep -qE "^! .*(host guard|kernel can.t filter)" "$WORK/guard-live.txt"; then
    echo "the guard wrote a warning on a host that can filter: $(grep -E '^! ' "$WORK/guard-live.txt")"; fail=1
  fi

  # The table itself: the address sets, the trusted uids, and the output chain that
  # is the rule (s5n-host is hostguard.TableName, spelled here because a shell
  # script imports no Go).
  guard_table=$(docker exec "$guard_node" nft list table inet s5n-host 2>&1) || true
  echo "  the node's table: $(printf '%s' "$guard_table" | tr '\n' ' ' | cut -c1-200)"
  case "$guard_table" in *"set cluster4"*) ;; *) echo "the guard's table has no cluster4 set"; fail=1 ;; esac
  case "$guard_table" in *"set trusted"*) ;; *) echo "the guard's table has no trusted set"; fail=1 ;; esac
  case "$guard_table" in *"chain output"*) ;; *) echo "the guard's table has no output chain"; fail=1 ;; esac
  if [ "$($K get node -o jsonpath='{.items[0].spec.podCIDRs[*]}' | wc -w)" -gt 1 ]; then
    case "$guard_table" in *"set cluster6"*) ;; *) echo "the guard's table has no cluster6 set on a dual-stack cluster"; fail=1 ;; esac
  fi

  # The dial the rule decides: root reaches a pod, uid 65534 is refused, and with
  # the table gone 65534 reaches it again. The address is the one the guard's own
  # proof dials: the Envoy Gateway controller, which no NetworkPolicy covers, so
  # the table is the only thing that can refuse it. The target is read before each
  # probe: the controller moves with its pod.
  guard_probe_target() {
    local ip port
    ip=$($K -n envoy-gateway-system get pod -l control-plane=envoy-gateway -o jsonpath='{.items[0].status.podIP}') || return 1
    port=$($K -n envoy-gateway-system get svc envoy-gateway -o jsonpath='{.spec.ports[0].port}') || return 1
    [ -n "$ip" ] && [ -n "$port" ] || return 1
    printf '%s:%s' "$ip" "$port"
  }
  probe_target=$(guard_probe_target) ||
    { echo "could not read the controller pod's address and port to dial"; fail=1; }
  echo "  the guard's proof addresses the cluster: ${probe_target}"
  root_code=0
  box_node_root "$guard_node" host-guard probe --address "$probe_target" >"$WORK/probe-root.txt" 2>&1 || root_code=$?
  nobody_code=0
  box_node_nobody "$guard_node" host-guard probe --address "$probe_target" >"$WORK/probe-nobody.txt" 2>&1 || nobody_code=$?
  echo "  box host-guard probe ${probe_target}: root ${root_code}, uid 65534 ${nobody_code}: $(head -1 "$WORK/probe-nobody.txt")"
  [ "$root_code" = 0 ] || { echo "root did not reach the pod through the guard (${root_code})"; fail=1; }
  [ "$nobody_code" = 3 ] || { echo "uid 65534 was not refused by the guard (${nobody_code}, want 3)"; fail=1; }

  # The cluster survives a rule on its own host. A guard that stops kubelet or the
  # control plane shows up over minutes, not at once, so the cluster runs its own
  # traffic for two minutes before every pod is read again.
  sleep 120
  if ! $K -n "$NS" wait --for=condition=Ready pod -l 'app.kubernetes.io/instance=s5n,s5n.io/app' --timeout=120s >/dev/null 2>&1; then
    echo "an app pod is not Ready two minutes after the guard was written:"; $K -n "$NS" get pods; fail=1
  fi
  if ! $K -n kube-system wait --for=condition=Ready pod --all --timeout=120s >/dev/null 2>&1; then
    echo "a kube-system pod is not Ready two minutes after the guard was written:"; $K -n kube-system get pods; fail=1
  fi
  # A pod kubelet itself starts and probes under the guard.
  $K -n "$NS" rollout restart statefulset/filebrowser >/dev/null || fail=1
  $K -n "$NS" rollout status statefulset/filebrowser --timeout=300s >/dev/null 2>&1 ||
    { echo "FileBrowser did not come back with the host guard on: kubelet's probes are being refused"; fail=1; }
  login_after=$(https_get "$gw_addr" /auth/ "$WORK/pebble-root.pem")
  app_after=$(https_get "$gw_addr" /sonarr/ping "$WORK/pebble-root.pem")
  echo "  through the Gateway with the guard on: /auth/ ${login_after}, /sonarr/ping ${app_after}"
  [ "$login_after" = "$login_before" ] ||
    { echo "the login page answered ${login_after} with the guard, ${login_before} before it"; fail=1; }
  [ "$app_after" = "$app_before" ] ||
    { echo "an app route answered ${app_after} with the guard, ${app_before} before it"; fail=1; }

  # A second write replaces the table, never adds a second one.
  guard2_code=0
  node_bootstrap "$guard_node" box_node_root "$WORK/guard-live2.txt" || guard2_code=$?
  cat "$WORK/guard-live2.txt"
  [ "$guard2_code" = 0 ] || { echo "the guard's second write exited ${guard2_code}"; fail=1; }
  tables=$(docker exec "$guard_node" nft list tables inet 2>/dev/null | grep -cx 'table inet s5n-host' || true)
  echo "  tables named s5n-host after the second write: ${tables}"
  [ "$tables" = 1 ] || { echo "the second write left ${tables} s5n-host tables, want one"; fail=1; }

  # Off is the table gone and the uid free again; load is the boot unit's command.
  unload_code=0
  box_node_root "$guard_node" host-guard unload --record "$WORK/cluster.yaml" >"$WORK/guard-unload.txt" 2>&1 || unload_code=$?
  cat "$WORK/guard-unload.txt"
  [ "$unload_code" = 0 ] || { echo "box host-guard unload exited ${unload_code}"; fail=1; }
  tables=$(docker exec "$guard_node" nft list tables inet 2>/dev/null | grep -cx 'table inet s5n-host' || true)
  echo "  tables named s5n-host after unload: ${tables}"
  [ "$tables" = 0 ] || { echo "unload left ${tables} s5n-host tables"; fail=1; }
  nobody_code=0
  probe_target=$(guard_probe_target) || { echo "could not read the controller pod's address after unload"; fail=1; }
  for i in $(seq 1 5); do
    nobody_code=0
    box_node_nobody "$guard_node" host-guard probe --address "$probe_target" >"$WORK/probe-off.txt" 2>&1 || nobody_code=$?
    [ "$nobody_code" = 0 ] && break
    sleep 1
  done
  echo "  box host-guard probe ${probe_target} with the guard off: uid 65534 ${nobody_code}: $(head -1 "$WORK/probe-off.txt")"
  [ "$nobody_code" = 0 ] || { echo "uid 65534 was still refused with the guard off (${nobody_code})"; fail=1; }
  load_code=0
  box_node_root "$guard_node" host-guard load --record "$WORK/cluster.yaml" >"$WORK/guard-load.txt" 2>&1 || load_code=$?
  cat "$WORK/guard-load.txt"
  [ "$load_code" = 0 ] || { echo "box host-guard load exited ${load_code}"; fail=1; }
  tables=$(docker exec "$guard_node" nft list tables inet 2>/dev/null | grep -cx 'table inet s5n-host' || true)
  echo "  tables named s5n-host after load: ${tables}"
  [ "$tables" = 1 ] || { echo "load put back ${tables} s5n-host tables, want one"; fail=1; }
  nobody_code=0
  box_node_nobody "$guard_node" host-guard probe --address "$probe_target" >/dev/null 2>&1 || nobody_code=$?
  [ "$nobody_code" = 3 ] || { echo "the loaded guard did not refuse uid 65534 (${nobody_code})"; fail=1; }

  # Off again: the rest of this scenario starts from no table, as it did before.
  box_node_root "$guard_node" host-guard unload --record "$WORK/cluster.yaml" >/dev/null 2>&1 || fail=1
  tables=$(docker exec "$guard_node" nft list tables inet 2>/dev/null | grep -cx 'table inet s5n-host' || true)
  [ "$tables" = 0 ] || { echo "the guard's last unload left ${tables} s5n-host tables"; fail=1; }

  # ---- a host that cannot filter packets -------------------------------------
  # The same bootstrap as root with no NET_ADMIN, which is what a container VPS
  # gives box: it says so once, leaves no table, records the fact in box's own
  # state, and touches neither root's answer nor status's truth.
  log "the host guard: root without NET_ADMIN says so and the run carries on"
  guard_conf_before=$(sha256sum "$WORK/box.yaml" | cut -d' ' -f1)
  nocap_code=0
  node_bootstrap "$guard_node" box_node_root_nocap "$WORK/guard-nocap.txt" || nocap_code=$?
  cat "$WORK/guard-nocap.txt"
  [ "$nocap_code" = 0 ] ||
    { echo "box bootstrap without NET_ADMIN exited ${nocap_code}, want the run to carry on"; fail=1; }
  grep -qF "host guard off: this kernel can't filter packets" "$WORK/guard-nocap.txt" ||
    { echo "the screen does not say the guard is off because the kernel cannot filter"; fail=1; }
  guard_conf_after=$(sha256sum "$WORK/box.yaml" | cut -d' ' -f1)
  echo "  box.yaml with no NET_ADMIN: ${guard_conf_after}"
  [ "$guard_conf_after" = "$guard_conf_before" ] ||
    { echo "a host that cannot filter packets rewrote root's answer"; fail=1; }
  [ -f "$WORK/guard-state" ] ||
    { echo "the run did not record the host that cannot filter packets"; fail=1; }
  tables=$(docker exec "$guard_node" nft list tables inet 2>/dev/null | grep -cx 'table inet s5n-host' || true)
  echo "  tables named s5n-host with no NET_ADMIN: ${tables}"
  [ "$tables" = 0 ] || { echo "a run without NET_ADMIN left ${tables} s5n-host tables"; fail=1; }
  guard_status=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" --guard-state "$WORK/guard-state" 2>&1) || true
  echo "  box status: $(printf '%s\n' "$guard_status" | sed -n 2p)"
  case "$(printf '%s\n' "$guard_status" | sed -n 2p)" in
    *"guard off · kernel can't filter"*) ;;
    *) echo "box status does not lead with a guard that cannot filter: $(printf '%s\n' "$guard_status" | sed -n 2p)"; fail=1 ;;
  esac

  # A last unload: nothing of this block may filter anything after it.
  box_node_root "$guard_node" host-guard unload --record "$WORK/cluster.yaml" >/dev/null 2>&1 || fail=1
  box_node_stop

  # ---- a box with no apps at all --------------------------------------------
  # An empty box is a state box installs and reports: what `box configure --apps none`
  # writes and what migrate apply adopts into. The release must still be deployed
  # and the Job must publish an ok receipt -- it is the release's Helm hook, so a
  # Job that failed on an app-less config would make an empty box uninstallable.
  log "box configure --apps none: every app off is an install, not a refusal"
  APPS=none
  if configure "$WORK/configure-none.txt"; then
    cat "$WORK/configure-none.txt"
  else
    cat "$WORK/configure-none.txt"; fail=1
  fi
  apps_on=$(python3 - "$WORK/values.yaml" <<'PY' || true
import sys, yaml
values = yaml.safe_load(open(sys.argv[1])) or {}
print(",".join(n for n, a in (values.get("apps") or {}).items() if (a or {}).get("enabled")))
PY
  )
  echo "  apps on after --apps none: ${apps_on:-none}"
  [ -z "$apps_on" ] || { echo "the values still have ${apps_on} on after --apps none"; fail=1; }
  grep -qF "nothing runs yet" "$WORK/configure-none.txt" ||
    { echo "configure did not say what an empty box is"; fail=1; }
  # The wiring Job ran inside that apply: its receipt is the one `box apply` waits for.
  wiring_status=$(status_field 'd["status"]' 2>/dev/null || echo missing)
  created=$(status_field 'd["writes"]["created"]' 2>/dev/null || echo missing)
  updated=$(status_field 'd["writes"]["updated"]' 2>/dev/null || echo missing)
  echo "  receipt after --apps none: ${wiring_status}, created ${created}, updated ${updated}"
  [ "$wiring_status" = ok ] || { echo "the Job's receipt is ${wiring_status}, want ok: it is the release's hook"; fail=1; }
  if [ "$created" != 0 ] || [ "$updated" != 0 ]; then
    echo "a run with no apps created ${created} and updated ${updated} objects"; fail=1
  fi

  # And nothing of the apps is left running: an app-less release has no workload.
  apps_pods() {
    $K -n "$NS" get pods -o name 2>/dev/null |
      grep -cE 'pod/(qbittorrent|sonarr|radarr|lidarr|bazarr|sabnzbd|filebrowser|prowlarr|plex|tautulli|seerr|qui|autobrr|maintainerr|pbh|navidrome)(-|$)' || true
  }
  for i in $(seq 1 120); do
    [ "$(apps_pods)" = 0 ] && break
    sleep 2
  done
  echo "  app pods after --apps none: $(apps_pods)"
  [ "$(apps_pods)" = 0 ] ||
    { echo "the apps are still running after --apps none: $($K -n "$NS" get pods -o name | tr '\n' ' ')"; fail=1; }

  # `box status` is the screen an operator reads, and an empty box is on it: a header
  # naming the release, no problem, and an apps block with no rows.
  if ! status_out=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1); then
    echo "box status failed on an empty box"
    printf '%s\n' "${status_out}"; fail=1
  fi
  echo "  box status: ${status_out}"
  status_first=$(printf '%s\n' "$status_out" | sed -n 1p)
  case "$status_first" in
    *"· s5n ${CHART_VERSION}") ;;
    *) echo "box status does not report the deployed release on an empty box: ${status_first}"; fail=1 ;;
  esac
  grep -qE '^  ● ok ' < <(sed -n 2p <<<"$status_out") ||
    { echo "box status lists a problem on an empty box"; fail=1; }
  grep -qxF "apps" <<<"$status_out" ||
    { echo "box status has no apps block on an empty box"; fail=1; }
  # The heading is followed by its one `none` row, never by an app.
  grep -qxF '· none' < <(sed -n '/^apps$/,+1p' <<<"$status_out") ||
    { echo "the apps block on an empty box does not say none"; fail=1; }

  # ---- the claims outlive the release ----------------------------------------
  # `helm uninstall` must not take the data: the claims and their volumes are not
  # release objects, which is what "not Helm's" means. Worth asserting, not assuming.
  log "helm uninstall keeps the claims and their volumes"
  $HELM uninstall s5n -n "$NS" >/dev/null 2>&1 || { echo "helm uninstall failed"; fail=1; }
  for kind in data config; do
    pv=${NS}-s5n-${kind}
    $K get pv "$pv" >/dev/null 2>&1 || { echo "helm uninstall deleted ${pv}"; fail=1; }
    $K -n "$NS" get pvc "$pv" >/dev/null 2>&1 || { echo "helm uninstall deleted claim ${pv}"; fail=1; }
    echo "  ${pv}: PV and claim still there"
  done

  # ---- a chart nothing signed ------------------------------------------------
  # Every release above was signed, which is why box installed it. This one is pushed
  # with nothing on the page, and box must refuse it by name before it touches the
  # release: the registry, the page and the refusal are all the real ones.
  log "a chart no signature covers is refused, and nothing of it is installed"
  unsigned=$(next_patch "$CHART_VERSION") || true
  [ -n "$unsigned" ] || { echo "could not name a version above ${CHART_VERSION}"; fail=1; return 0; }
  rm -rf "$WORK/chart-unsigned"
  cp -R charts/s5n "$WORK/chart-unsigned"
  sed -i "s/^version: .*/version: ${unsigned}/" "$WORK/chart-unsigned/Chart.yaml"
  helm package "$WORK/chart-unsigned" --destination "$WORK/charts" >/dev/null
  helm push "$WORK/charts/s5n-${unsigned}.tgz" "oci://127.0.0.1:${REGISTRY_PORT}/charts" --plain-http >/dev/null
  unsigned_sig="${RELEASES}/releases/download/s5n-v${unsigned}/chart.sig"
  if [ -e "$unsigned_sig" ]; then
    echo "${unsigned_sig} exists: the unsigned case proves nothing"; fail=1
  fi
  echo "  published s5n ${unsigned} with nothing at ${unsigned_sig}"
  unsigned_code=0
  "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --chart-version "$unsigned" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/unsigned.txt" 2>&1 || unsigned_code=$?
  echo "  box apply --chart-version ${unsigned}: exit ${unsigned_code}"
  [ "$unsigned_code" != 0 ] ||
    { echo "box installed a chart that nothing signed"; cat "$WORK/unsigned.txt"; fail=1; }
  grep -qF "no signature at ${CHART_RELEASES}/releases/download/s5n-v${unsigned}/chart.sig" "$WORK/unsigned.txt" ||
    { echo "the refusal does not name the missing signature:"; tail -3 "$WORK/unsigned.txt"; fail=1; }
  # The refusal is the chart's, not a cluster's: it comes before a client and a revision.
  unsigned_rev=$(helm_revision "$NS") || true
  [ "$unsigned_rev" = 0 ] ||
    { echo "the unsigned chart got as far as release revision ${unsigned_rev}"; fail=1; }
}

# install_metallb puts MetalLB on the cluster the way a user would: the upstream
# manifest and an L2 pool from the top of the kind docker network, not through box.
# It sets MANUAL_POOL; the preinstalled scenario needs an address layer box did not
# install and must not touch.
# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
install_metallb() {
  log "MetalLB ${METALLB_VERSION} from the upstream manifest, not through box"
  fetch_url "https://raw.githubusercontent.com/metallb/metallb/${METALLB_VERSION}/config/manifests/metallb-native.yaml" | $K apply -f - >/dev/null
  $K -n metallb-system rollout status deploy/controller --timeout=180s
  $K -n metallb-system rollout status daemonset/speaker --timeout=180s
  # The pool below passes MetalLB's validating webhook, which the controller serves;
  # wait for its endpoints and retry the apply, because an endpoint address only says
  # the pod is Ready and the webhook can still be loading its certificate.
  for i in $(seq 1 30); do
    ep=$($K -n metallb-system get endpoints metallb-webhook-service -o jsonpath='{.subsets[0].addresses[0].ip}' 2>/dev/null || true)
    [ -n "$ep" ] && break
    sleep 2
  done

  # Carve a small L2 pool from the top of the kind subnet, as hack/e2e-kind.sh does;
  # the name is deliberately not box's, so s5n-pool existing at all means a bug. Every
  # kind cluster here puts its nodes on that one bridge and announces its addresses
  # there, so the block is chosen by this checkout's id: 32 blocks of 8 from the top,
  # which docker's IPAM never reaches.
  kind_subnet=$(docker network inspect kind -f '{{range .IPAM.Config}}{{.Subnet}} {{end}}' | tr ' ' '\n' | grep -v ':' | head -1)
  pool=$(python3 - "$kind_subnet" "${E2E_ID}:${SCENARIO}" <<'PY'
import hashlib, ipaddress, sys
hosts = list(ipaddress.ip_network(sys.argv[1], strict=False).hosts())
block = int(hashlib.sha256(sys.argv[2].encode()).hexdigest()[:8], 16) % 32
ips = hosts[-8 * (block + 1):len(hosts) - 8 * block]
print(f"{ips[0]}-{ips[-1]}")
PY
)
  echo "  address pool: ${pool}"
  preinstalled_pool() {
    $K apply -f - >/dev/null <<EOF
apiVersion: metallb.io/v1beta1
kind: IPAddressPool
metadata:
  name: pre-existing-pool
  namespace: metallb-system
spec:
  addresses:
    - ${pool}
---
apiVersion: metallb.io/v1beta1
kind: L2Advertisement
metadata:
  name: pre-existing-l2
  namespace: metallb-system
spec:
  ipAddressPools:
    - pre-existing-pool
EOF
  }
  for i in $(seq 1 30); do
    preinstalled_pool 2>"$WORK/metallb.err" && break
    [ "$i" = 30 ] && { cat "$WORK/metallb.err" >&2; fail=1; }
    sleep 2
  done
  MANUAL_POOL=$pool
}

