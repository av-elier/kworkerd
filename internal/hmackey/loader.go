package hmackey

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Loader is the runnable that reads or creates the key Secret once the
// manager is elected, and holds the key in a Holder.
type Loader struct {
	client    ctrlclient.Client
	namespace string
	holder    *Holder
}

// NewLoader returns a loader that reads the Secret in namespace through
// client, which must have no cache (roadmap D3), and fills holder.
func NewLoader(client ctrlclient.Client, namespace string, holder *Holder) *Loader {
	return &Loader{client: client, namespace: namespace, holder: holder}
}

// NeedLeaderElection makes the manager run the loader only once elected.
func (l *Loader) NeedLeaderElection() bool { return true }

// Start reads the key, creates the Secret when it does not exist, and
// waits until the manager stops. A Secret of the wrong shape is an error
// that stops the manager.
func (l *Loader) Start(ctx context.Context) error {
	key, err := l.load(ctx)
	if err != nil {
		return err
	}
	l.holder.Set(key)
	<-ctx.Done()
	return nil
}

func (l *Loader) load(ctx context.Context) ([]byte, error) {
	name := types.NamespacedName{Namespace: l.namespace, Name: SecretName}
	secret := &corev1.Secret{}
	err := l.client.Get(ctx, name, secret)
	if apierrors.IsNotFound(err) {
		key, err := l.create(ctx, name)
		if err != nil {
			return nil, err
		}
		return key, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the Secret %s: %w", name, err)
	}
	return keyOf(secret, name)
}

// create creates the Secret with a new key and returns the key. When
// another instance created the Secret first, the Secret is read instead.
func (l *Loader) create(ctx context.Context, name types.NamespacedName) ([]byte, error) {
	key, err := NewKey()
	if err != nil {
		return nil, err
	}
	immutable := true
	created := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: SecretName, Namespace: l.namespace},
		Immutable:  &immutable,
		Data:       map[string][]byte{KeyEntry: key},
	}
	err = l.client.Create(ctx, created)
	if err == nil {
		return key, nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("creating the Secret %s: %w", name, err)
	}
	existing := &corev1.Secret{}
	if err := l.client.Get(ctx, name, existing); err != nil {
		return nil, fmt.Errorf("reading the Secret %s: %w", name, err)
	}
	return keyOf(existing, name)
}

// keyOf returns the key of a Secret, and refuses a Secret of another shape.
func keyOf(secret *corev1.Secret, name types.NamespacedName) ([]byte, error) {
	key, ok := secret.Data[KeyEntry]
	if !ok {
		return nil, fmt.Errorf("the Secret %s has no entry %q", name, KeyEntry)
	}
	if len(key) != Size {
		return nil, fmt.Errorf("the entry %q of the Secret %s holds %d bytes, want %d", KeyEntry, name, len(key), Size)
	}
	return key, nil
}
