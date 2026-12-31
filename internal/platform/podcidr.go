package platform

import "context"

// PodCIDRs is the cluster's pod network, every CIDR of every node.
//
// It is what an app trusting a forwarded address must be told: the peer is the Gateway's
// proxy pod, which changes on every restart, so the network it lives in is the only
// stable answer. The read is the Nodes' spec.podCIDRs; a node naming none is skipped, and
// none at all returns an empty list rather than a guess. Not a namespace (GatewayFrom):
// this is whose word about the client is trusted once it connects.
func PodCIDRs(ctx context.Context, kubeconfig string) ([]string, error) {
	k, err := NewCluster(kubeconfig)
	if err != nil {
		return nil, err
	}
	return k.allPodCIDRs(ctx)
}
