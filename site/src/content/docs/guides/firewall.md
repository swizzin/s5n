---
title: Firewall
description: The ports a box listens on, and a host firewall that closes the rest.
---

The seedbox needs 80, 443, each torrent client's peer port and Syncthing's sync port open
to the internet. The cluster also listens on other ports, on every address. They only
serve health checks and metrics, not secrets or the datastore, but we recommend closing
them.

box doesn't firewall incoming connections. (The [host guard](/start/install/#host-guard)
only covers host processes reaching Kubernetes networking.) Use the firewall you already
run, or the nftables setup below.

## What listens

| port | process | from outside |
|---|---|---|
| 22 | sshd | yours to decide |
| 80, 443 | the gateway | open |
| each torrent client's peer port, tcp and udp | qBittorrent, Transmission, rTorrent, Deluge | open |
| the sync port, tcp and udp | Syncthing | open |
| Deluge's thin-client port, if you turn it on | Deluge | open |
| 6443 | kube-apiserver | close |
| 10250 | kubelet | close |
| 2380 | kine metrics | close |
| 10256 | kube-proxy health | close |
| 20244 | kube-router health | close |
| 179 | kube-router BGP, node address only | close |
| 9120 | MetalLB speaker metrics | close |
| 7946 | MetalLB memberlist, on boxes installed before box disabled it | close |
| 30000-32767 | the gateway's health check NodePort | close |

`box configure` prints each port it picks (`qbittorrent torrent port 30081`, `sync port
30002`). Each number is kept in the grant under its app: torrent clients are `apps.<client>.torrent.port`, Deluge's
desktop-client port is `apps.deluge.thinClient.port`, and Syncthing's is
`apps.syncthing.sync.port`. To list every listening port on your server:

```sh
sudo ss -ltnup
```

80, 443 and the peer ports are forwarded straight to the seedbox's pods and never reach
the host's input chain. A firewall that only filters input leaves them open without a rule.

## firewalld

Servers in the Fedora family need nothing more. firewalld's default zone already blocks
every port above, and box adds the cluster's networks to the trusted zone when it installs
the cluster ([Requirements](/start/requirements/)).

## nftables

For any other server, this sets up one nftables table of its own, loaded before the network
comes up.

`/etc/host-firewall.nft`:

```
table inet host-firewall
delete table inet host-firewall

table inet host-firewall {
	chain input {
		type filter hook input priority filter; policy drop;

		ct state established,related accept
		ct state invalid drop
		iif lo accept

		# Pods reach the API server, the kubelet and DNS on the host.
		ip saddr 10.244.0.0/16 accept
		ip6 saddr fd5a:5a5a::/108 accept

		ip protocol icmp accept
		meta l4proto ipv6-icmp accept
		ip6 saddr fe80::/10 udp dport 546 accept

		tcp dport 22 accept
	}
}
```

`/etc/systemd/system/host-firewall.service`:

```ini
[Unit]
Description=Host firewall
Wants=network-pre.target
Before=network-pre.target
DefaultDependencies=no

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/nft -f /etc/host-firewall.nft
ExecStop=/usr/sbin/nft delete table inet host-firewall

[Install]
WantedBy=multi-user.target
```

```sh
sudo nft -c -f /etc/host-firewall.nft
sudo systemctl daemon-reload
sudo systemctl enable --now host-firewall.service
```

- **Keep sshd's port in the ruleset** before you load it. Add any other port the host itself
  serves the same way: `tcp dport { 22, 2222 } accept`.
- **Don't put it in `/etc/nftables.conf`.** That file starts with `flush ruleset`, which
  deletes the cluster's tables and the host guard along with yours. The table above only
  replaces itself.
- **`10.244.0.0/16` and `fd5a:5a5a::/108` are the pod networks box installs.** If box didn't install your
  cluster, use your own:

  ```sh
  kubectl get nodes -o jsonpath='{.items[*].spec.podCIDRs}'
  ```

## Check it

From another machine, against the box's public address:

```sh
nc -zv -w 3 <address> 443      # open
nc -zv -w 3 <address> 6443     # times out
```

Then run `box status` on the server and check that every app is ready.
