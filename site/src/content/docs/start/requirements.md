---
title: Requirements
description: What s5n assumes about the server it runs on.
---

## Basic assumptions

- Single-node clusters.
- Local storage.
- Cloud providers (EKS, GKE and the like) are out of scope.
- No bare IP. Every box needs a DNS name, and a record for each app served at its own
  name (Seerr, Plex's web app, PeerBanHelper); a wildcard covers them all.
- Runs wherever `k0s`, `k3s` or `kubeadm` runs.
- Hosts running firewalld (the Fedora family) work out of the box: when box installs the
  cluster, it lets the cluster's own networks through the firewall. On a cluster you
  already run, it prints the commands instead of guessing at its networks.

## Hardware

This will grow as testing does. Kubernetes has overhead, and s5n may not suit low-powered
hardware: expect around 800 MB of RAM for an idle k0s.
