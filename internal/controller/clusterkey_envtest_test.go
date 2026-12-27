package controller_test

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// readyStore creates a ClusterStore in Workload Identity mode and marks its
// status Ready=True (as the store controller does), with cleanup.
func readyStore(t *testing.T, c ctrlclient.Client, name string) *v1alpha1.ClusterStore {
	t.Helper()
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://" + name},
	}
	if err := c.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		current := &v1alpha1.ClusterStore{}
		if err := c.Get(context.Background(), apitypes.NamespacedName{Name: name}, current); err != nil {
			return
		}
		if len(current.Finalizers) > 0 {
			patch := ctrlclient.MergeFrom(current.DeepCopy())
			current.Finalizers = nil
			_ = c.Patch(context.Background(), current, patch)
		}
		_ = c.Delete(context.Background(), current)
	})
	if _, err := controller.WriteStatus(t.Context(), c, store, true, func(status controller.StatusNext) {
		controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondBucketReachable, controller.Unknown, controller.ReasonProbedByWorkloadPods, "probed by pods"), store.GetGeneration(), time.Now())
		controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondReady, controller.True, "", "store ready"), store.GetGeneration(), time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

// clusterKeyWorker creates an inline Worker pointing to storeName.
func clusterKeyWorker(t *testing.T, c ctrlclient.Client, ns, name, storeName string) *v1alpha1.Worker {
	t.Helper()
	worker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
		},
	}
	if storeName != "" {
		worker.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: ptr.To(storeName)}
	}
	if err := c.Create(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	return worker
}

func getClusterKeyWorker(t *testing.T, c ctrlclient.Client, ns, name string) *v1alpha1.Worker {
	t.Helper()
	w := &v1alpha1.Worker{}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: name}, w); err != nil {
		t.Fatal(err)
	}
	return w
}

func assertValidClusterKey(t *testing.T, secret *corev1.Secret, worker *v1alpha1.Worker) string {
	t.Helper()
	if secret.Type != corev1.SecretTypeOpaque {
		t.Fatalf("Secret type = %q, want Opaque", secret.Type)
	}
	if secret.Immutable == nil || !*secret.Immutable {
		t.Fatal("Secret.Immutable must be true")
	}
	key := string(secret.Data[controller.ClusterKeyEntry])
	if len(key) != controller.ClusterKeyBytes*2 || key != strings.ToLower(key) {
		t.Fatalf("cluster key length/case invalid: len=%d", len(key))
	}
	if raw, err := hex.DecodeString(key); err != nil || len(raw) != controller.ClusterKeyBytes {
		t.Fatalf("cluster key did not decode to %d bytes: %v", controller.ClusterKeyBytes, err)
	}
	ref := metav1.GetControllerOf(secret)
	if ref == nil || ref.UID != worker.UID || ref.BlockOwnerDeletion == nil || !*ref.BlockOwnerDeletion {
		t.Fatalf("Secret OwnerReference = %+v, want controller ref to UID %s with blockOwnerDeletion=true", ref, worker.UID)
	}
	if secret.Labels[controller.ManagedByLabel] != controller.ManagedByValue ||
		secret.Labels[controller.NameLabel] != worker.Name ||
		secret.Labels[controller.ComponentLabel] != controller.ComponentClusterKey {
		t.Fatalf("Secret labels = %v", secret.Labels)
	}
	return key
}

// alreadyExistsClient injects a Secret right before Create so the
// AlreadyExists -> ErrConflict path is exercised deterministically.
type alreadyExistsClient struct {
	ctrlclient.Client
	beforeCreate func(ctrlclient.Object)
}

func (a *alreadyExistsClient) Create(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
	if a.beforeCreate != nil {
		hook := a.beforeCreate
		a.beforeCreate = nil
		hook(obj)
	}
	return a.Client.Create(ctx, obj, opts...)
}

func TestClusterKeyLifecycle(t *testing.T) {
	c := direct
	ns := harness.NewNamespace(t)
	storeName := envtest.UniqueName("ck-store")
	store := readyStore(t, c, storeName)
	reconciler := controller.NewWorkerReconciler(c, c, nil, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("ck-creds"),
		Interval:             5 * time.Second,
	}, testRuntimeOptions)
	req := func(name string) reconcile.Request {
		return reconcile.Request{NamespacedName: apitypes.NamespacedName{Namespace: ns, Name: name}}
	}

	// 1. Created on first bind for two Workers with distinct 64-hex keys,
	// and requeue is set even in Workload Identity mode.
	wa := clusterKeyWorker(t, c, ns, "wa", store.Name)
	wb := clusterKeyWorker(t, c, ns, "wb", store.Name)
	res, err := reconciler.Reconcile(t.Context(), req(wa.Name))
	if err != nil {
		t.Fatalf("first reconcile wa: %v", err)
	}
	if res.RequeueAfter != 5*time.Second {
		t.Fatalf("RequeueAfter = %s, want 5s on Workload Identity store", res.RequeueAfter)
	}
	if _, err := reconciler.Reconcile(t.Context(), req(wb.Name)); err != nil {
		t.Fatalf("first reconcile wb: %v", err)
	}
	wa = getClusterKeyWorker(t, c, ns, wa.Name)
	wb = getClusterKeyWorker(t, c, ns, wb.Name)
	secA, secB := &corev1.Secret{}, &corev1.Secret{}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wa)}, secA); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wb)}, secB); err != nil {
		t.Fatal(err)
	}
	keyA := assertValidClusterKey(t, secA, wa)
	keyB := assertValidClusterKey(t, secB, wb)
	if keyA == keyB {
		t.Fatal("two Workers received identical cluster keys")
	}
	ckCond := controller.FindCondition(wa.Status.Conditions, controller.CondClusterKeyReady)
	if ckCond == nil || ckCond.Status != controller.True {
		t.Fatalf("ClusterKeyReady = %+v, want True", ckCond)
	}
	if strings.Contains(ckCond.Message, keyA) {
		t.Fatal("cluster key leaked into ClusterKeyReady message")
	}

	// 2. Repeated reconcile writes nothing: Secret RV and Worker RV unchanged.
	secARV, waRV := secA.ResourceVersion, wa.ResourceVersion
	res, err = reconciler.Reconcile(t.Context(), req(wa.Name))
	if err != nil {
		t.Fatalf("second reconcile wa: %v", err)
	}
	if res.RequeueAfter != 5*time.Second {
		t.Fatalf("second RequeueAfter = %s, want 5s", res.RequeueAfter)
	}
	waAfter := getClusterKeyWorker(t, c, ns, wa.Name)
	secAAfter := &corev1.Secret{}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wa)}, secAAfter); err != nil {
		t.Fatal(err)
	}
	if secAAfter.ResourceVersion != secARV || waAfter.ResourceVersion != waRV {
		t.Fatalf("repeated reconcile wrote: Secret RV %s->%s, Worker RV %s->%s", secARV, secAAfter.ResourceVersion, waRV, waAfter.ResourceVersion)
	}

	// 3. Delete cluster key: next reconcile reports ClusterKeyMissing and
	// does NOT regenerate a Secret.
	if err := c.Delete(t.Context(), secA); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(t.Context(), req(wa.Name)); err != nil {
		t.Fatalf("reconcile after delete: %v", err)
	}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wa)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("deleted cluster key was regenerated or not absent: %v", err)
	}
	wa = getClusterKeyWorker(t, c, ns, wa.Name)
	ckCond = controller.FindCondition(wa.Status.Conditions, controller.CondClusterKeyReady)
	readyCond := controller.FindCondition(wa.Status.Conditions, controller.CondReady)
	if ckCond == nil || ckCond.Status != controller.False || ckCond.Reason != controller.ReasonClusterKeyMissing {
		t.Fatalf("ClusterKeyReady = %+v, want False/ClusterKeyMissing", ckCond)
	}
	if readyCond == nil || readyCond.Status != controller.False || readyCond.Reason != controller.ReasonClusterKeyMissing {
		t.Fatalf("Ready = %+v, want False/ClusterKeyMissing", readyCond)
	}

	// 4. Transient foreign Secret after key loss must NOT erase keyWasCreated
	// or allow regeneration after the foreign Secret is removed.
	foreign := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.ClusterKeyName(wa)},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{"note": []byte("foreign")},
	}
	if err := c.Create(t.Context(), foreign); err != nil {
		t.Fatal(err)
	}
	foreignRV := foreign.ResourceVersion
	if _, err := reconciler.Reconcile(t.Context(), req(wa.Name)); err != nil {
		t.Fatalf("reconcile with transient foreign Secret: %v", err)
	}
	foreignCheck := &corev1.Secret{}
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(foreign), foreignCheck); err != nil {
		t.Fatal(err)
	}
	if foreignCheck.ResourceVersion != foreignRV {
		t.Fatal("transient foreign Secret was modified")
	}
	wa = getClusterKeyWorker(t, c, ns, wa.Name)
	ckCond = controller.FindCondition(wa.Status.Conditions, controller.CondClusterKeyReady)
	if ckCond == nil || ckCond.Status != controller.False || ckCond.Reason != controller.ReasonClusterKeyMissing {
		t.Fatalf("ClusterKeyReady with transient foreign = %+v, want False/ClusterKeyMissing", ckCond)
	}
	if err := c.Delete(t.Context(), foreign); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(t.Context(), req(wa.Name)); err != nil {
		t.Fatalf("reconcile after deleting transient foreign: %v", err)
	}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wa)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("cluster key was regenerated after transient foreign Secret: %v", err)
	}
	wa = getClusterKeyWorker(t, c, ns, wa.Name)
	ckCond = controller.FindCondition(wa.Status.Conditions, controller.CondClusterKeyReady)
	if ckCond == nil || ckCond.Status != controller.False || ckCond.Reason != controller.ReasonClusterKeyMissing {
		t.Fatalf("ClusterKeyReady after transient foreign gone = %+v, want False/ClusterKeyMissing", ckCond)
	}

	// 5. Manually restoring the managed Secret recovers ClusterKeyReady=True.
	secARestore := secA.DeepCopy()
	secARestore.ResourceVersion = ""
	secARestore.UID = ""
	if err := c.Create(t.Context(), secARestore); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(t.Context(), req(wa.Name)); err != nil {
		t.Fatalf("reconcile after restore: %v", err)
	}
	wa = getClusterKeyWorker(t, c, ns, wa.Name)
	ckCond = controller.FindCondition(wa.Status.Conditions, controller.CondClusterKeyReady)
	if ckCond == nil || ckCond.Status != controller.True {
		t.Fatalf("ClusterKeyReady after restore = %+v, want True", ckCond)
	}
}

func TestClusterKeyNotCreatedBeforeReadyAndPreservedOnRevocation(t *testing.T) {
	c := direct
	ns := harness.NewNamespace(t)
	storeName := envtest.UniqueName("ck-gate")
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: storeName},
		Spec: v1alpha1.ClusterStoreSpec{
			Bucket: "s3://" + storeName,
			AllowedNamespaces: &v1alpha1.AllowedNamespaces{
				From:     ptr.To("Selector"),
				Selector: &v1alpha1.NamespaceSelector{MatchLabels: map[string]string{"allow": "yes"}},
			},
		},
	}
	if err := c.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		current := &v1alpha1.ClusterStore{}
		if err := c.Get(context.Background(), apitypes.NamespacedName{Name: storeName}, current); err != nil {
			return
		}
		if len(current.Finalizers) > 0 {
			patch := ctrlclient.MergeFrom(current.DeepCopy())
			current.Finalizers = nil
			_ = c.Patch(context.Background(), current, patch)
		}
		_ = c.Delete(context.Background(), current)
	})
	if _, err := controller.WriteStatus(t.Context(), c, store, true, func(status controller.StatusNext) {
		controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondBucketReachable, controller.Unknown, controller.ReasonProbedByWorkloadPods, "probed"), store.GetGeneration(), time.Now())
		controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondReady, controller.True, "", "ready"), store.GetGeneration(), time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	reconciler := controller.NewWorkerReconciler(c, c, nil, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("ck-creds"),
		Interval:             5 * time.Second,
	}, testRuntimeOptions)

	// Namespace not admitted: no key created.
	wk := clusterKeyWorker(t, c, ns, "gated", store.Name)
	req := reconcile.Request{NamespacedName: apitypes.NamespacedName{Namespace: ns, Name: wk.Name}}
	if _, err := reconciler.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wk)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("key created while NamespaceNotAllowed: %v", err)
	}

	// Admit namespace: key is created.
	nsObj := &corev1.Namespace{}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Name: ns}, nsObj); err != nil {
		t.Fatal(err)
	}
	nsObj.Labels = map[string]string{"allow": "yes"}
	if err := c.Update(t.Context(), nsObj); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	keySecret := &corev1.Secret{}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wk)}, keySecret); err != nil {
		t.Fatal(err)
	}
	origRV, origVal := keySecret.ResourceVersion, string(keySecret.Data[controller.ClusterKeyEntry])

	// Revoke admission: key stays intact and ClusterKeyReady stays True.
	nsObj.Labels = nil
	if err := c.Update(t.Context(), nsObj); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	afterRevoke := &corev1.Secret{}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wk)}, afterRevoke); err != nil {
		t.Fatalf("key removed on revocation: %v", err)
	}
	if afterRevoke.ResourceVersion != origRV || string(afterRevoke.Data[controller.ClusterKeyEntry]) != origVal {
		t.Fatal("key changed on revocation")
	}
	wkAfter := getClusterKeyWorker(t, c, ns, wk.Name)
	ckCond := controller.FindCondition(wkAfter.Status.Conditions, controller.CondClusterKeyReady)
	if ckCond == nil || ckCond.Status != controller.True {
		t.Fatalf("ClusterKeyReady after revocation = %+v, want preserved True", ckCond)
	}

	// Re-admit: reuses the exact same key.
	nsObj.Labels = map[string]string{"allow": "yes"}
	if err := c.Update(t.Context(), nsObj); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	afterReadmit := &corev1.Secret{}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wk)}, afterReadmit); err != nil {
		t.Fatal(err)
	}
	if afterReadmit.ResourceVersion != origRV || string(afterReadmit.Data[controller.ClusterKeyEntry]) != origVal {
		t.Fatal("key changed after re-admission")
	}
}

func TestClusterKeyForeignBeforeCreationAndMissingOwnerRef(t *testing.T) {
	c := direct
	ns := harness.NewNamespace(t)
	store := readyStore(t, c, envtest.UniqueName("ck-foreign"))
	reconciler := controller.NewWorkerReconciler(c, c, nil, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("ck-creds"),
		Interval:             5 * time.Second,
	}, testRuntimeOptions)

	cases := []struct {
		name   string
		secret func(*v1alpha1.Worker) *corev1.Secret
	}{
		{
			name: "unlabelled",
			secret: func(w *v1alpha1.Worker) *corev1.Secret {
				return &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.ClusterKeyName(w)},
					Data:       map[string][]byte{"x": []byte("keep")},
				}
			},
		},
		{
			name: "labelled without controller ownerRef",
			secret: func(w *v1alpha1.Worker) *corev1.Secret {
				return &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: ns,
						Name:      controller.ClusterKeyName(w),
						Labels: map[string]string{
							controller.ManagedByLabel: controller.ManagedByValue,
							controller.NameLabel:      w.Name,
							controller.ComponentLabel: controller.ComponentClusterKey,
						},
					},
					Data: map[string][]byte{controller.ClusterKeyEntry: []byte("keep")},
				}
			},
		},
		{
			name: "wrong NameLabel",
			secret: func(w *v1alpha1.Worker) *corev1.Secret {
				return &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: ns,
						Name:      controller.ClusterKeyName(w),
						Labels: map[string]string{
							controller.ManagedByLabel: controller.ManagedByValue,
							controller.NameLabel:      "other-worker",
							controller.ComponentLabel: controller.ComponentClusterKey,
						},
					},
					Data: map[string][]byte{controller.ClusterKeyEntry: []byte("keep")},
				}
			},
		},
		{
			name: "wrong controller ownerRef",
			secret: func(w *v1alpha1.Worker) *corev1.Secret {
				return &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: ns,
						Name:      controller.ClusterKeyName(w),
						Labels: map[string]string{
							controller.ManagedByLabel: controller.ManagedByValue,
							controller.NameLabel:      w.Name,
							controller.ComponentLabel: controller.ComponentClusterKey,
						},
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         v1alpha1.GroupVersion.String(),
							Kind:               "Worker",
							Name:               "other-worker",
							UID:                apitypes.UID("00000000-0000-0000-0000-000000000001"),
							Controller:         ptr.To(true),
							BlockOwnerDeletion: ptr.To(true),
						}},
					},
					Data: map[string][]byte{controller.ClusterKeyEntry: []byte("keep")},
				}
			},
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// #nosec G115 -- small loop index mapped to ASCII worker suffix 'a'+i.
			wk := clusterKeyWorker(t, c, ns, "fk-"+string(rune('a'+i)), store.Name)
			foreign := tc.secret(wk)
			if err := c.Create(t.Context(), foreign); err != nil {
				t.Fatal(err)
			}
			rv := foreign.ResourceVersion
			req := reconcile.Request{NamespacedName: apitypes.NamespacedName{Namespace: ns, Name: wk.Name}}
			if _, err := reconciler.Reconcile(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			still := &corev1.Secret{}
			if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(foreign), still); err != nil {
				t.Fatal(err)
			}
			if still.ResourceVersion != rv {
				t.Fatal("foreign Secret was modified")
			}
			wkAfter := getClusterKeyWorker(t, c, ns, wk.Name)
			ck := controller.FindCondition(wkAfter.Status.Conditions, controller.CondClusterKeyReady)
			rd := controller.FindCondition(wkAfter.Status.Conditions, controller.CondReady)
			if ck == nil || ck.Status != controller.False || ck.Reason != controller.ReasonForeignObject || !strings.Contains(ck.Message, "Secret") {
				t.Fatalf("ClusterKeyReady = %+v, want False/ForeignObject naming Secret", ck)
			}
			if rd == nil || rd.Status != controller.False || rd.Reason != controller.ReasonForeignObject {
				t.Fatalf("Ready = %+v, want False/ForeignObject", rd)
			}

			// Removing the foreign Secret lets the controller create the key.
			if err := c.Delete(t.Context(), foreign); err != nil {
				t.Fatal(err)
			}
			if _, err := reconciler.Reconcile(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			created := &corev1.Secret{}
			if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wk)}, created); err != nil {
				t.Fatalf("key not created after removing foreign Secret: %v", err)
			}
			assertValidClusterKey(t, created, wk)
		})
	}
}

func TestClusterKeyAlreadyExistsRace(t *testing.T) {
	c := direct
	ns := harness.NewNamespace(t)
	store := readyStore(t, c, envtest.UniqueName("ck-race"))
	wk := clusterKeyWorker(t, c, ns, "race", store.Name)
	hooked := &alreadyExistsClient{
		Client: c,
		beforeCreate: func(obj ctrlclient.Object) {
			if s, ok := obj.(*corev1.Secret); ok && s.Name == controller.ClusterKeyName(wk) {
				_ = c.Create(context.Background(), &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: s.Name},
					Data:       map[string][]byte{"note": []byte("raced")},
				})
			}
		},
	}
	reconciler := controller.NewWorkerReconciler(c, hooked, nil, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("ck-creds"),
		Interval:             5 * time.Second,
	}, testRuntimeOptions)
	req := reconcile.Request{NamespacedName: apitypes.NamespacedName{Namespace: ns, Name: wk.Name}}
	res, err := reconciler.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("AlreadyExists race returned error %v, want conflict wait", err)
	}
	if res.RequeueAfter != controller.ConflictWait {
		t.Fatalf("RequeueAfter = %s, want ConflictWait (%s)", res.RequeueAfter, controller.ConflictWait)
	}
	if _, err := reconciler.Reconcile(t.Context(), req); err != nil {
		t.Fatalf("second reconcile after race: %v", err)
	}
	wkAfter := getClusterKeyWorker(t, c, ns, wk.Name)
	ck := controller.FindCondition(wkAfter.Status.Conditions, controller.CondClusterKeyReady)
	if ck == nil || ck.Status != controller.False || ck.Reason != controller.ReasonForeignObject {
		t.Fatalf("ClusterKeyReady after race = %+v, want False/ForeignObject", ck)
	}
}

func TestClusterKeyAlreadyExistsRaceManaged(t *testing.T) {
	c := direct
	ns := harness.NewNamespace(t)
	store := readyStore(t, c, envtest.UniqueName("ck-race-m"))
	wk := clusterKeyWorker(t, c, ns, "race-m", store.Name)
	var precreated *corev1.Secret
	hooked := &alreadyExistsClient{
		Client: c,
		beforeCreate: func(obj ctrlclient.Object) {
			if s, ok := obj.(*corev1.Secret); ok && s.Name == controller.ClusterKeyName(wk) {
				built, err := controller.NewClusterKeySecret(wk, strings.Repeat("b", controller.ClusterKeyBytes*2), harness.Scheme)
				if err != nil {
					t.Errorf("building managed race Secret: %v", err)
					return
				}
				if err := c.Create(context.Background(), built); err != nil {
					t.Errorf("creating managed race Secret: %v", err)
					return
				}
				precreated = built
			}
		},
	}
	reconciler := controller.NewWorkerReconciler(c, hooked, nil, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("ck-creds"),
		Interval:             5 * time.Second,
	}, testRuntimeOptions)
	req := reconcile.Request{NamespacedName: apitypes.NamespacedName{Namespace: ns, Name: wk.Name}}
	res, err := reconciler.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("AlreadyExists managed race returned error %v, want conflict wait", err)
	}
	if res.RequeueAfter != controller.ConflictWait {
		t.Fatalf("RequeueAfter = %s, want ConflictWait (%s)", res.RequeueAfter, controller.ConflictWait)
	}
	if _, err := reconciler.Reconcile(t.Context(), req); err != nil {
		t.Fatalf("second reconcile after managed race: %v", err)
	}
	wkAfter := getClusterKeyWorker(t, c, ns, wk.Name)
	ck := controller.FindCondition(wkAfter.Status.Conditions, controller.CondClusterKeyReady)
	if ck == nil || ck.Status != controller.True {
		t.Fatalf("ClusterKeyReady after managed race = %+v, want True", ck)
	}
	stored := &corev1.Secret{}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wk)}, stored); err != nil {
		t.Fatal(err)
	}
	if precreated == nil || stored.ResourceVersion != precreated.ResourceVersion {
		t.Fatal("managed Secret created during race was replaced or missing")
	}
}

func TestClusterKeyGatesNoDefaultTerminatingAndRefusedProjection(t *testing.T) {
	c := direct
	ns := harness.NewNamespace(t)
	credsNS := envtest.UniqueName("ck-static-creds")
	ensureAPINamespace(t, credsNS)
	reconciler := controller.NewWorkerReconciler(c, c, nil, controller.ProjectionOptions{
		CredentialsNamespace: credsNS,
		Interval:             5 * time.Second,
	}, testRuntimeOptions)

	// 1. NoDefaultStore: no key created.
	noDef := clusterKeyWorker(t, c, ns, "no-def", "")
	if _, err := reconciler.Reconcile(t.Context(), reconcile.Request{NamespacedName: apitypes.NamespacedName{Namespace: ns, Name: noDef.Name}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(noDef)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("key created under NoDefaultStore: %v", err)
	}

	// 2. StoreTerminating: no key created.
	termStore := readyStore(t, c, envtest.UniqueName("ck-term"))
	termStore.Finalizers = []string{controller.InUseFinalizer}
	if err := c.Update(t.Context(), termStore); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(t.Context(), termStore); err != nil {
		t.Fatal(err)
	}
	termWk := clusterKeyWorker(t, c, ns, "term-wk", termStore.Name)
	if _, err := reconciler.Reconcile(t.Context(), reconcile.Request{NamespacedName: apitypes.NamespacedName{Namespace: ns, Name: termWk.Name}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(termWk)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("key created under StoreTerminating: %v", err)
	}

	// 3. Static-credential store with refused projection: no key created until
	// the blocking object is removed; once removed, key is created.
	srcSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: credsNS, Name: "src"},
		Type:       corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"AWS_ACCESS_KEY_ID":     []byte("AKIAEXAMPLE"),
			"AWS_SECRET_ACCESS_KEY": []byte("secret-value"),
		},
	}
	if err := c.Create(t.Context(), srcSecret); err != nil {
		t.Fatal(err)
	}
	staticName := envtest.UniqueName("ck-static")
	staticStore := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: staticName},
		Spec: v1alpha1.ClusterStoreSpec{
			Bucket:               "s3://" + staticName,
			CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{Namespace: credsNS, Name: "src"},
		},
	}
	if err := c.Create(t.Context(), staticStore); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		current := &v1alpha1.ClusterStore{}
		if err := c.Get(context.Background(), apitypes.NamespacedName{Name: staticName}, current); err != nil {
			return
		}
		if len(current.Finalizers) > 0 {
			patch := ctrlclient.MergeFrom(current.DeepCopy())
			current.Finalizers = nil
			_ = c.Patch(context.Background(), current, patch)
		}
		_ = c.Delete(context.Background(), current)
	})
	if _, err := controller.WriteStatus(t.Context(), c, staticStore, true, func(status controller.StatusNext) {
		controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondBucketReachable, controller.True, "", "ok"), staticStore.GetGeneration(), time.Now())
		controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondReady, controller.True, "", "ok"), staticStore.GetGeneration(), time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	staticWk := clusterKeyWorker(t, c, ns, "static-wk", staticStore.Name)
	blocker := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.StoreCredsName(staticWk)},
		Type:       corev1.SecretTypeOpaque,
		Immutable:  ptr.To(true),
		Data:       map[string][]byte{"other": []byte("block")},
	}
	if err := c.Create(t.Context(), blocker); err != nil {
		t.Fatal(err)
	}
	req := reconcile.Request{NamespacedName: apitypes.NamespacedName{Namespace: ns, Name: staticWk.Name}}
	if _, err := reconciler.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(staticWk)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("key created while projection was refused: %v", err)
	}
	if err := c.Delete(t.Context(), blocker); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	created := &corev1.Secret{}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(staticWk)}, created); err != nil {
		t.Fatalf("key not created for static-credential store after blocker removed: %v", err)
	}
	staticWk = getClusterKeyWorker(t, c, ns, staticWk.Name)
	assertValidClusterKey(t, created, staticWk)
	if ck := controller.FindCondition(staticWk.Status.Conditions, controller.CondClusterKeyReady); ck == nil || ck.Status != controller.True {
		t.Fatalf("ClusterKeyReady for static store = %+v, want True", ck)
	}

	// 4. Step 7 StoreCondition(store).Status == True gate: a bound store
	// that transitions to BucketUnreachable preserves ClusterKeyReady=True;
	// a new Worker on a BucketUnreachable store gets no cluster key.
	if err := c.Get(t.Context(), apitypes.NamespacedName{Name: staticStore.Name}, staticStore); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.WriteStatus(t.Context(), c, staticStore, true, func(status controller.StatusNext) {
		controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondBucketReachable, controller.False, controller.ReasonBucketUnreachable, "down"), staticStore.GetGeneration(), time.Now())
		controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondReady, controller.False, controller.ReasonBucketUnreachable, "down"), staticStore.GetGeneration(), time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	staticWk = getClusterKeyWorker(t, c, ns, staticWk.Name)
	if ck := controller.FindCondition(staticWk.Status.Conditions, controller.CondClusterKeyReady); ck == nil || ck.Status != controller.True {
		t.Fatalf("ClusterKeyReady after store became BucketUnreachable = %+v, want preserved True", ck)
	}
	unreadyWk := clusterKeyWorker(t, c, ns, "unready-wk", staticStore.Name)
	if _, err := reconciler.Reconcile(t.Context(), reconcile.Request{NamespacedName: apitypes.NamespacedName{Namespace: ns, Name: unreadyWk.Name}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(unreadyWk)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("key created while store was BucketUnreachable: %v", err)
	}
}

type failingPatchClient struct {
	ctrlclient.Client
	failErr error
}

func (f *failingPatchClient) Patch(ctx context.Context, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
	if obj.GetObjectKind().GroupVersionKind().Kind == "Secret" && f.failErr != nil {
		return f.failErr
	}
	return f.Client.Patch(ctx, obj, patch, opts...)
}

func TestClusterKeyPatchErrorRoutesToFail(t *testing.T) {
	c := direct
	ns := harness.NewNamespace(t)
	store := readyStore(t, c, envtest.UniqueName("ck-perr"))
	wk := clusterKeyWorker(t, c, ns, "perr", store.Name)
	req := reconcile.Request{NamespacedName: apitypes.NamespacedName{Namespace: ns, Name: wk.Name}}

	// 1. Before creation: Patch returns InternalError -> Reconcile fails with
	// ReconcileError and creates no Secret.
	failing := &failingPatchClient{
		Client:  c,
		failErr: apierrors.NewInternalError(errors.New("apiserver boom")),
	}
	reconciler := controller.NewWorkerReconciler(c, failing, nil, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("ck-creds"),
		Interval:             5 * time.Second,
	}, testRuntimeOptions)
	if _, err := reconciler.Reconcile(t.Context(), req); err == nil {
		t.Fatal("expected non-nil error when Secret Patch returns InternalError before creation")
	}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wk)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("key created despite Secret Patch error: %v", err)
	}
	wk = getClusterKeyWorker(t, c, ns, wk.Name)
	if rd := controller.FindCondition(wk.Status.Conditions, controller.CondReady); rd == nil || rd.Status != controller.False || rd.Reason != controller.ReasonReconcileError {
		t.Fatalf("Ready before creation = %+v, want False/ReconcileError", rd)
	}

	// 2. Create the key cleanly, then inject InternalError on Patch ->
	// Reconcile fails with ReconcileError and preserves ClusterKeyReady=True.
	normal := controller.NewWorkerReconciler(c, c, nil, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("ck-creds"),
		Interval:             5 * time.Second,
	}, testRuntimeOptions)
	if _, err := normal.Reconcile(t.Context(), req); err != nil {
		t.Fatalf("normal reconcile: %v", err)
	}
	if _, err := reconciler.Reconcile(t.Context(), req); err == nil {
		t.Fatal("expected non-nil error when Secret Patch returns InternalError after creation")
	}
	wk = getClusterKeyWorker(t, c, ns, wk.Name)
	if rd := controller.FindCondition(wk.Status.Conditions, controller.CondReady); rd == nil || rd.Status != controller.False || rd.Reason != controller.ReasonReconcileError {
		t.Fatalf("Ready after creation = %+v, want False/ReconcileError", rd)
	}
	if ck := controller.FindCondition(wk.Status.Conditions, controller.CondClusterKeyReady); ck == nil || ck.Status != controller.True {
		t.Fatalf("ClusterKeyReady after Patch error = %+v, want preserved True", ck)
	}
}
