---
title: Requirements
description: What s5n assumes about the server it runs on.
---

## Basic assumptions

- Only single-node clusters are supported
- s5n is designed to work with local storage (`hostPath`)
- Cloud providers (EKS, GKE and the like) are out of scope
- No bare IP. Every box needs a DNS name (`example.com`), and a record for each app served at its own
  name (Seerr, Plex's web app, PeerBanHelper); a wildcard covers them all (`*.example.com`).
- Runs wherever `k0s`, `k3s` or `kubeadm` runs.
- Hosts running firewalld (the Fedora family) work out of the box: when box installs the
  cluster, it lets the cluster's own networks through the firewall. On a cluster you
  already run, it prints the commands instead of guessing at its networks.

## Supporting Software

If you allow box to manage your cluster or these are not currently installed, you don't have to worry about these.

- A CNI that supports the [network policy](https://kubernetes.io/docs/concepts/services-networking/network-policies/) extension
  - Flannel is the best-known Kubernetes CNI that _does not_ support `NetworkPolicy` rules
  - [kube-router](https://www.kube-router.io/) (the k0s default), [calico](https://docs.tigera.io/calico/latest/about/) and [cilium](https://cilium.io/) are all popular options that provide the necessary extensions
  - The network policy extension is a ___critical___ security feature. Without network policy support, you'll have no network isolation between pods and containers can freely scan the entire k8s network
- [cert-manager](https://cert-manager.io/) for TLS certificate management
- [Envoy Gateway](https://gateway.envoyproxy.io/) for HTTPRoute (ingress) management
- [MetalLB](https://metallb.io/) for supporting the load balancer service type on ports 80/443 to support Envoy
- [Authelia](https://www.authelia.com/) for SSO/OIDC

## Hardware

This will grow as testing does. Kubernetes has overhead, and s5n may not suit low-powered
hardware: expect around 800 MB of RAM for an idle k0s.
