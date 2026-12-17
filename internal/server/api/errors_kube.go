package api

import "gpuworks.ai/gpuworks/internal/server/messages"

// Kubernetes cluster codes (/kube/clusters, /kube/enroll).
const (
	// ErrorKubeClusterInvalid: a cluster parameter cannot be used
	// ({field}, {reason}).
	ErrorKubeClusterInvalid = "KUBE_CLUSTER_INVALID"
	// ErrorKubeClusterNameTaken: another cluster already has {name}.
	ErrorKubeClusterNameTaken = "KUBE_CLUSTER_NAME_TAKEN"
	// ErrorKubeClusterHasNodes: the cluster still has nodes; remove them first.
	ErrorKubeClusterHasNodes = messages.ErrorKubeClusterHasNodes
	// ErrorKubeEnrollRefused: the enrollment token is unknown, revoked or
	// belongs to another cluster ({reason}: unknown_token | other_cluster).
	ErrorKubeEnrollRefused = "KUBE_ENROLL_REFUSED"
	// ErrorKubeClusterSourceTaken: an entry was already made from cluster
	// {cluster} of the cloud account.
	ErrorKubeClusterSourceTaken = "KUBE_CLUSTER_SOURCE_TAKEN"
	// ErrorKubeClusterNoSource: the entry was not made from a cloud
	// account's cluster, so the server has no way into the cluster; apply
	// the manifest with kubectl.
	ErrorKubeClusterNoSource = "KUBE_CLUSTER_NO_SOURCE"
	// ErrorKubeClusterOperationFailed: applying to or removing from the
	// cluster failed at {step} (kubeconfig | api_server): {reason}.
	ErrorKubeClusterOperationFailed = "KUBE_CLUSTER_OPERATION_FAILED"
	// ErrorKubeSelectionDropsInstances: the new node selection leaves out
	// nodes that still run instances ({nodes}: node_uuid, node_name,
	// kube_node and deployments of each; {verified}: false when no agent
	// could be asked, so they only may be affected). The request is repeated
	// with confirm_drop_instances to go ahead, which first asks the instances
	// on those nodes to stop.
	ErrorKubeSelectionDropsInstances = "KUBE_SELECTION_DROPS_INSTANCES"
	// ErrorProviderInstanceInCluster: the instance is a node of the
	// account's Kubernetes cluster {cluster}; connect the cluster instead.
	ErrorProviderInstanceInCluster = "PROVIDER_INSTANCE_IN_CLUSTER"
	// ErrorProviderInstanceInHPCCluster: the instance is a compute node of
	// the account's HPC cluster {cluster}, whose queue powers and releases
	// it and which is connected as a cluster, not node by node (no agent is
	// installed on it by itself either).
	ErrorProviderInstanceInHPCCluster = "PROVIDER_INSTANCE_IN_HPC_CLUSTER"
)
