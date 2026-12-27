package hmackey

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// racingClient answers NotFound to the Get and AlreadyExists to the
// Create, as when another instance creates the Secret first, and then
// returns the Secret that the other instance created.
type racingClient struct {
	ctrlclient.Client
	existing *corev1.Secret
	gets     int
	creates  int
}

func (c *racingClient) Get(_ context.Context, _ ctrlclient.ObjectKey, obj ctrlclient.Object, _ ...ctrlclient.GetOption) error {
	c.gets++
	if c.gets == 1 {
		return apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, SecretName)
	}
	c.existing.DeepCopyInto(obj.(*corev1.Secret))
	return nil
}

func (c *racingClient) Create(_ context.Context, _ ctrlclient.Object, _ ...ctrlclient.CreateOption) error {
	c.creates++
	return apierrors.NewAlreadyExists(schema.GroupResource{Resource: "secrets"}, SecretName)
}

func TestLoaderReadsTheSecretAnotherInstanceCreated(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	client := &racingClient{existing: &corev1.Secret{Data: map[string][]byte{KeyEntry: key}}}
	var holder Holder
	loader := NewLoader(client, "kworkerd-controller", &holder)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- loader.Start(ctx) }()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Start: %v", err)
	}
	if client.gets != 2 || client.creates != 1 {
		t.Errorf("the loader read %d times and created %d times, want 2 reads around 1 creation", client.gets, client.creates)
	}
	if got, err := holder.Digest("x"); err != nil || got != Digest(key, "x") {
		t.Errorf("the holder digests %q with error %v, want the digest under the Secret's key", got, err)
	}
}

func TestLoaderRefusesASecretOfTheWrongShape(t *testing.T) {
	for name, data := range map[string]map[string][]byte{
		"no entry":    {},
		"short key":   {KeyEntry: make([]byte, Size-1)},
		"long key":    {KeyEntry: make([]byte, Size+1)},
		"other entry": {"other": make([]byte, Size)},
	} {
		t.Run(name, func(t *testing.T) {
			client := &racingClient{existing: &corev1.Secret{Data: data}}
			client.gets = 1 // the Secret exists: the next Get returns it
			var holder Holder
			loader := NewLoader(client, "kworkerd-controller", &holder)
			err := loader.Start(context.Background())
			if err == nil || !strings.Contains(err.Error(), SecretName) {
				t.Errorf("Start returned %v, want an error that names the Secret", err)
			}
			if client.creates != 0 {
				t.Errorf("the loader created a Secret over one that exists")
			}
			if holder.Ready() {
				t.Error("the holder read a key of the wrong shape")
			}
		})
	}
}
