package kube

// The built-in Kubernetes APIs that were deprecated and removed, from 1.16 on.
//
// Sources, read for this table and not recalled:
//   - Deprecated API Migration Guide, https://kubernetes.io/docs/reference/using-api/deprecation-guide/
//     (page last modified May 16, 2025; it lists the removals up to 1.32). It gives the
//     removed-in release and the replacement of each API.
//   - The prerelease-lifecycle tags of k8s.io/api v0.37.4 (APILifecycleDeprecated and
//     APILifecycleRemoved of every type), for the releases after 1.32 and for the release
//     that deprecated each API. TestDeprecationTableMatchesClientGo compares the table
//     with them, in both directions, so a k8s.io/api upgrade tells what to add.
//   - Six APIs of the guide have no type in k8s.io/api any more (PodSecurityPolicy,
//     HorizontalPodAutoscaler v2beta1/v2beta2, CustomResourceDefinition and APIService
//     v1beta1). Their removed-in release and replacement are the guide's; their
//     deprecated-in release is not in the guide and was not checked against a source.
//
// Group is "" for the core group. Replacement is the apiVersion to use instead, or ""
// when there is none (then note says what to do). Rows are sorted by the release that
// removed them.

// depRow is a row of the table, with the releases as text ("1.25") to keep it short.
type depRow struct{ group, version, kind, deprecated, removed, replacement, note string }

var depRows = []depRow{
	{"apps", "v1beta1", "ControllerRevision", "1.8", "1.16", "apps/v1", ""},
	{"apps", "v1beta1", "Deployment", "1.8", "1.16", "apps/v1", ""},
	{"apps", "v1beta1", "DeploymentRollback", "1.8", "1.16", "", "use kubectl rollout undo"},
	{"apps", "v1beta1", "Scale", "1.8", "1.16", "autoscaling/v1", ""},
	{"apps", "v1beta1", "StatefulSet", "1.8", "1.16", "apps/v1", ""},
	{"apps", "v1beta2", "ControllerRevision", "1.9", "1.16", "apps/v1", ""},
	{"apps", "v1beta2", "DaemonSet", "1.9", "1.16", "apps/v1", ""},
	{"apps", "v1beta2", "Deployment", "1.9", "1.16", "apps/v1", ""},
	{"apps", "v1beta2", "ReplicaSet", "1.9", "1.16", "apps/v1", ""},
	{"apps", "v1beta2", "Scale", "1.9", "1.16", "autoscaling/v1", ""},
	{"apps", "v1beta2", "StatefulSet", "1.9", "1.16", "apps/v1", ""},
	{"extensions", "v1beta1", "DaemonSet", "1.8", "1.16", "apps/v1", ""},
	{"extensions", "v1beta1", "Deployment", "1.8", "1.16", "apps/v1", ""},
	{"extensions", "v1beta1", "DeploymentRollback", "1.8", "1.16", "", "use kubectl rollout undo"},
	{"extensions", "v1beta1", "NetworkPolicy", "1.9", "1.16", "networking.k8s.io/v1", ""},
	{"extensions", "v1beta1", "PodSecurityPolicy", "1.10", "1.16", "policy/v1beta1", "use Pod Security Admission or a policy engine"},
	{"extensions", "v1beta1", "ReplicaSet", "1.8", "1.16", "apps/v1", ""},
	{"extensions", "v1beta1", "Scale", "1.2", "1.16", "autoscaling/v1", ""},
	{"admission.k8s.io", "v1beta1", "AdmissionReview", "1.19", "1.22", "admission.k8s.io/v1", ""},
	{"admissionregistration.k8s.io", "v1beta1", "MutatingWebhookConfiguration", "1.16", "1.22", "admissionregistration.k8s.io/v1", ""},
	{"admissionregistration.k8s.io", "v1beta1", "ValidatingWebhookConfiguration", "1.16", "1.22", "admissionregistration.k8s.io/v1", ""},
	{"apiextensions.k8s.io", "v1beta1", "CustomResourceDefinition", "1.16", "1.22", "apiextensions.k8s.io/v1", ""},
	{"apiregistration.k8s.io", "v1beta1", "APIService", "1.19", "1.22", "apiregistration.k8s.io/v1", ""},
	{"authentication.k8s.io", "v1beta1", "TokenReview", "1.19", "1.22", "authentication.k8s.io/v1", ""},
	{"authorization.k8s.io", "v1beta1", "LocalSubjectAccessReview", "1.19", "1.22", "authorization.k8s.io/v1", ""},
	{"authorization.k8s.io", "v1beta1", "SelfSubjectAccessReview", "1.19", "1.22", "authorization.k8s.io/v1", ""},
	{"authorization.k8s.io", "v1beta1", "SelfSubjectRulesReview", "1.19", "1.22", "authorization.k8s.io/v1", ""},
	{"authorization.k8s.io", "v1beta1", "SubjectAccessReview", "1.19", "1.22", "authorization.k8s.io/v1", ""},
	{"certificates.k8s.io", "v1beta1", "CertificateSigningRequest", "1.19", "1.22", "certificates.k8s.io/v1", ""},
	{"coordination.k8s.io", "v1beta1", "Lease", "1.19", "1.22", "coordination.k8s.io/v1", ""},
	{"extensions", "v1beta1", "Ingress", "1.14", "1.22", "networking.k8s.io/v1", ""},
	{"networking.k8s.io", "v1beta1", "Ingress", "1.19", "1.22", "networking.k8s.io/v1", ""},
	{"networking.k8s.io", "v1beta1", "IngressClass", "1.19", "1.22", "networking.k8s.io/v1", ""},
	{"rbac.authorization.k8s.io", "v1beta1", "ClusterRole", "1.17", "1.22", "rbac.authorization.k8s.io/v1", ""},
	{"rbac.authorization.k8s.io", "v1beta1", "ClusterRoleBinding", "1.17", "1.22", "rbac.authorization.k8s.io/v1", ""},
	{"rbac.authorization.k8s.io", "v1beta1", "Role", "1.17", "1.22", "rbac.authorization.k8s.io/v1", ""},
	{"rbac.authorization.k8s.io", "v1beta1", "RoleBinding", "1.17", "1.22", "rbac.authorization.k8s.io/v1", ""},
	{"scheduling.k8s.io", "v1beta1", "PriorityClass", "1.14", "1.22", "scheduling.k8s.io/v1", ""},
	{"storage.k8s.io", "v1beta1", "CSIDriver", "1.19", "1.22", "storage.k8s.io/v1", ""},
	{"storage.k8s.io", "v1beta1", "CSINode", "1.17", "1.22", "storage.k8s.io/v1", ""},
	{"storage.k8s.io", "v1beta1", "StorageClass", "1.19", "1.22", "storage.k8s.io/v1", ""},
	{"storage.k8s.io", "v1beta1", "VolumeAttachment", "1.19", "1.22", "storage.k8s.io/v1", ""},
	{"autoscaling", "v2beta1", "HorizontalPodAutoscaler", "1.22", "1.25", "autoscaling/v2", ""},
	{"batch", "v1beta1", "CronJob", "1.21", "1.25", "batch/v1", ""},
	{"discovery.k8s.io", "v1beta1", "EndpointSlice", "1.21", "1.25", "discovery.k8s.io/v1", ""},
	{"events.k8s.io", "v1beta1", "Event", "1.22", "1.25", "events.k8s.io/v1", ""},
	{"node.k8s.io", "v1beta1", "RuntimeClass", "1.22", "1.25", "node.k8s.io/v1", ""},
	{"policy", "v1beta1", "Eviction", "1.22", "1.25", "policy/v1", ""},
	{"policy", "v1beta1", "PodDisruptionBudget", "1.21", "1.25", "policy/v1", ""},
	{"policy", "v1beta1", "PodSecurityPolicy", "1.21", "1.25", "", "use Pod Security Admission or a policy engine"},
	{"autoscaling", "v2beta2", "HorizontalPodAutoscaler", "1.23", "1.26", "autoscaling/v2", ""},
	{"flowcontrol.apiserver.k8s.io", "v1beta1", "FlowSchema", "1.23", "1.26", "flowcontrol.apiserver.k8s.io/v1", ""},
	{"flowcontrol.apiserver.k8s.io", "v1beta1", "PriorityLevelConfiguration", "1.23", "1.26", "flowcontrol.apiserver.k8s.io/v1", ""},
	{"storage.k8s.io", "v1beta1", "CSIStorageCapacity", "1.24", "1.27", "storage.k8s.io/v1", ""},
	{"flowcontrol.apiserver.k8s.io", "v1beta2", "FlowSchema", "1.26", "1.29", "flowcontrol.apiserver.k8s.io/v1", ""},
	{"flowcontrol.apiserver.k8s.io", "v1beta2", "PriorityLevelConfiguration", "1.26", "1.29", "flowcontrol.apiserver.k8s.io/v1", ""},
	{"flowcontrol.apiserver.k8s.io", "v1beta3", "FlowSchema", "1.29", "1.32", "flowcontrol.apiserver.k8s.io/v1", ""},
	{"flowcontrol.apiserver.k8s.io", "v1beta3", "PriorityLevelConfiguration", "1.29", "1.32", "flowcontrol.apiserver.k8s.io/v1", ""},
	{"authentication.k8s.io", "v1beta1", "SelfSubjectReview", "1.30", "1.33", "authentication.k8s.io/v1", ""},
	{"admissionregistration.k8s.io", "v1beta1", "ValidatingAdmissionPolicy", "1.31", "1.34", "admissionregistration.k8s.io/v1", ""},
	{"admissionregistration.k8s.io", "v1beta1", "ValidatingAdmissionPolicyBinding", "1.31", "1.34", "admissionregistration.k8s.io/v1", ""},
	{"apidiscovery.k8s.io", "v2beta1", "APIGroupDiscovery", "1.32", "1.35", "apidiscovery.k8s.io/v2", ""},
	{"networking.k8s.io", "v1beta1", "IPAddress", "1.34", "1.37", "networking.k8s.io/v1", ""},
	{"networking.k8s.io", "v1beta1", "ServiceCIDR", "1.34", "1.37", "networking.k8s.io/v1", ""},
	{"storage.k8s.io", "v1beta1", "VolumeAttributesClass", "1.34", "1.37", "storage.k8s.io/v1", ""},
	{"resource.k8s.io", "v1beta1", "DeviceClass", "1.35", "1.38", "resource.k8s.io/v1", ""},
	{"resource.k8s.io", "v1beta1", "ResourceClaim", "1.35", "1.38", "resource.k8s.io/v1", ""},
	{"resource.k8s.io", "v1beta1", "ResourceClaimTemplate", "1.35", "1.38", "resource.k8s.io/v1", ""},
	{"resource.k8s.io", "v1beta1", "ResourceSlice", "1.35", "1.38", "resource.k8s.io/v1", ""},
	{"coordination.k8s.io", "v1beta1", "LeaseCandidate", "1.36", "1.39", "", ""},
	{"resource.k8s.io", "v1beta2", "DeviceClass", "1.36", "1.39", "resource.k8s.io/v1", ""},
	{"resource.k8s.io", "v1beta2", "ResourceClaim", "1.36", "1.39", "resource.k8s.io/v1", ""},
	{"resource.k8s.io", "v1beta2", "ResourceClaimTemplate", "1.36", "1.39", "resource.k8s.io/v1", ""},
	{"resource.k8s.io", "v1beta2", "ResourceSlice", "1.36", "1.39", "resource.k8s.io/v1", ""},
	{"admissionregistration.k8s.io", "v1beta1", "MutatingAdmissionPolicy", "1.37", "1.40", "admissionregistration.k8s.io/v1", ""},
	{"admissionregistration.k8s.io", "v1beta1", "MutatingAdmissionPolicyBinding", "1.37", "1.40", "admissionregistration.k8s.io/v1", ""},
	{"certificates.k8s.io", "v1beta1", "ClusterTrustBundle", "1.37", "1.40", "certificates.k8s.io/v1", ""},
	{"certificates.k8s.io", "v1beta1", "PodCertificateRequest", "1.37", "1.40", "certificates.k8s.io/v1", ""},
	{"storagemigration.k8s.io", "v1beta1", "StorageVersionMigration", "1.37", "1.40", "storagemigration.k8s.io/v1", ""},
	{"resource.k8s.io", "v1beta2", "DeviceTaintRule", "1.39", "1.42", "resource.k8s.io/v1", ""},
	{"scheduling.k8s.io", "v1beta1", "PodGroup", "1.40", "1.43", "", ""},
	{"scheduling.k8s.io", "v1beta1", "Workload", "1.40", "1.43", "", ""},
}
