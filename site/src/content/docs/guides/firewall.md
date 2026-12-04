---
title: Firewall
description: What a box listens on, and a host firewall that closes the rest.
---

The seedbox needs three ports from outside: 80, 443 and the torrent port. The cluster under it
listens on more, on every address. None of those serves a secret or the datastore; they answer
health and metrics. box does not firewall the host. Close them with the firewall you run.

## What listens

| port | process | from outside |
|---|---|---|
| 22 | sshd | yours to decide |
| 80, 443 | the gateway | open |
| the torrent port, tcp and udp | qBittorrent | open |
| 6443 | kube-apiserver | close |
| 10250 | kubelet | close |
| 2380 | kine metrics | close |
| 10256 | kube-proxy health | close |
| 20244 | kube-router health | close |
| 179 | kube-router BGP, node address only | close |
| 9120 | MetalLB speaker metrics | close |
| 7946 | MetalLB memberlist, boxes installed before 0.7.2 | close |
| 30000-32767 | the gateway's health check NodePort | close |

The torrent port is the one `box apply` prints (`torrent port 30081`), set by
`apps.qbittorrent.torrent.port`. List the rest on your own box:

```sh
sudo ss -ltnup
```

80, 443 and the torrent port are forwarded to the seedbox's pods. They never reach the
host's input chain, so a firewall that filters only input leaves them open without a rule.

## firewalld

Hosts in the Fedora family need nothing more. firewalld's default zone already refuses every
port above, and box adds the cluster's networks to the trusted zone when it installs the
cluster ([Requirements](/start/requirements/)).

## nftables

Any other host. One table of its own, loaded before the network comes up.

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
- **Don't put it in `/etc/nftables.conf`.** The distribution's file starts with
  `flush ruleset`, which deletes the cluster's own tables and box's host guard along with
  yours. The table above replaces only itself.
- **`10.244.0.0/16` is the pod network box installs.** On a cluster box did not install, use
  your own:

  ```sh
  kubectl get nodes -o jsonpath='{.items[*].spec.podCIDRs}'
  ```

## Check it

From another machine, against the box's public address:

```sh
nc -zv -w 3 <address> 443      # open
nc -zv -w 3 <address> 6443     # times out
```

Then `box status` on the box: every app ready.
