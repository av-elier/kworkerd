package controller

// This file holds the RBAC markers of the manager. controller-gen reads
// them and writes config/rbac/role.yaml (hack/manifests.sh): a ClusterRole
// for the cluster, and a Role for what is confined to the namespace of the
// controller. The tables of test/manifests/rbac_test.go are the contract:
// the test asks the API server, through SubjectAccessReview, that every
// verb of the tables is granted and that the refusals it names hold, and
// fails when the roles grant a pair the tables do not list. No write verb
// is granted before the code that uses it exists; the read verbs of the
// kinds the roadmap names are granted ahead, and a block that writes one
// adds the verb with its rows, in its review.

// +kubebuilder:rbac:groups=kworkerd.io,resources=clusterstores,verbs=get;list;watch
// Step 7.2 adds patch on workers so PatchFinalizers can manage the purge
// finalizer on the main resource. Because the CRD exposes only status and
// scale subresources, patch also authorizes spec patches (accepted v1alpha1
// single-operator risk; admission-policy restriction to /metadata/finalizers
// is carried as a hardening follow-up).
// +kubebuilder:rbac:groups=kworkerd.io,resources=workers,verbs=get;list;watch;patch;delete

// The projections of the credentials of a Worker (Block 3.3), the
// children of Block 4, and the purge Job of Block 7.2 carry a controller
// owner reference to the Worker that blocks its deletion until they are
// gone. The admission plugin OwnerReferencesPermissionEnforcement, on by
// default on a cluster, lets them be written only by an account that can
// update the finalizers of the owner, so workers/finalizers update stays
// load-bearing alongside the Worker purge finalizer.
// +kubebuilder:rbac:groups=kworkerd.io,resources=workers/finalizers,verbs=update
// +kubebuilder:rbac:groups=kworkerd.io,resources=workers/status;clusterstores/status,verbs=patch

// Block 3.1 claims a store for a Worker and releases it when nothing
// references it: both patch the finalizers of the main resource.
// +kubebuilder:rbac:groups=kworkerd.io,resources=clusterstores,verbs=patch

// Namespaces, ConfigMaps, and managed Worker children. Leader election
// stays in the Role below (kworkerd-controller). Step 6.2
// granted cluster-wide get on secrets, and Step 6.3 adds cluster-wide
// list/watch on secrets plus get on serviceaccounts (completing Entry
// Decision #1) so the single value-stripping RefCache can watch Secret
// and ConfigMap rotations while Client.Cache.DisableFor keeps r.client
// uncached (D3).
// +kubebuilder:rbac:groups="",resources=namespaces;configmaps,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;patch
// +kubebuilder:rbac:groups=apps,resources=replicasets,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups=node.k8s.io,resources=runtimeclasses,verbs=get
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;patch
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=policy,resources=poddisruptionbudgets,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=httproutes,verbs=get;list;watch;create;patch;delete

// The leader election lives in the namespace of the controller only. The
// Lease is read and updated by name; its create cannot be confined by name.
// Since Block 3.3 and Steps 6.2-6.3, the ClusterRole grants create, delete,
// get, list, patch, and watch on Secrets and ConfigMaps cluster-wide, so
// Step 9.1 (#13) removed the redundant kworkerd-system Role and the
// redundant kworkerd-controller Secret rules (manifest cleanup only —
// effective ClusterRole permissions are unchanged; controller code refuses
// operator-managed Secrets and SA tokens, and kworkerd-controller /
// kworkerd-system remain privileged non-tenant namespaces).
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;update,namespace=kworkerd-controller,resourceNames=kworkerd-controller
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=create,namespace=kworkerd-controller
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch,namespace=kworkerd-controller

// Block 12.1 emits events.k8s.io/v1 Events about Workers and ClusterStores
// in their own namespaces through the recorder of the manager, so create
// and patch on events.k8s.io/events are granted cluster-wide. The core
// ""/events rule above stays confined to the namespace of the controller
// for leader-election compatibility.
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Block 3.2 probes the bucket of a store with static credentials, reading
// through the direct client in --credentials-secret-namespace only. Block
// 3.3 added cluster-wide create, patch, and delete on Secrets and
// ConfigMaps for projections; Step 6.2 added cluster-wide get on Secrets;
// Step 6.3 adds list/watch on Secrets for the unified value-stripping
// RefCache (separate markers leave the combined secrets;configmaps
// create;patch;delete rule intact; controller-gen merges them).
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get
// +kubebuilder:rbac:groups="",resources=secrets,verbs=list;watch
// +kubebuilder:rbac:groups="",resources=secrets;configmaps,verbs=create;patch;delete
