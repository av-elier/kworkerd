package controller

import (
	"errors"
	"time"

	"golang.org/x/time/rate"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// Backoff of a failing object: the first retry waits a second, each
// further one twice as long, and no retry waits more than five minutes.
// The bucket bounds the whole controller to ten reconciles per second
// with a burst of a hundred, so that an outage of the API server does not
// turn every object into one request per second.
const (
	BackoffBase time.Duration = time.Second
	BackoffCap  time.Duration = 5 * time.Minute
	// ConflictWait is how long a reconcile that met a conflict waits before
	// it runs again.
	ConflictWait time.Duration = time.Second
)

// NewRateLimiter returns the limiter every controller of kworkerd uses.
func NewRateLimiter() workqueue.TypedRateLimiter[reconcile.Request] {
	return workqueue.NewTypedMaxOfRateLimiter[reconcile.Request](
		workqueue.NewTypedItemExponentialFailureRateLimiter[reconcile.Request](BackoffBase, BackoffCap),
		&workqueue.TypedBucketRateLimiter[reconcile.Request]{Limiter: rate.NewLimiter(rate.Limit(10), 100)},
	)
}

// ControllerOptions returns the options every controller of kworkerd is
// built with (concurrency 1).
func ControllerOptions() ctrl.TypedOptions[reconcile.Request] {
	return ControllerOptionsWithConcurrency(1)
}

// ControllerOptionsWithConcurrency returns controller options with the shared
// rate limiter and MaxConcurrentReconciles set to n (values <= 0 default to 1).
func ControllerOptionsWithConcurrency(n int) ctrl.TypedOptions[reconcile.Request] {
	if n <= 0 {
		n = 1
	}
	return ctrl.TypedOptions[reconcile.Request]{
		RateLimiter:             NewRateLimiter(),
		MaxConcurrentReconciles: n,
	}
}

// Outcome turns the error of a reconcile into what the controller returns:
// a conflict is a wait of ConflictWait, because the object moved on and
// the next reconcile reads it again; any other error is returned so that
// the backoff applies. A nil error is a completed reconcile.
func Outcome(err error) (reconcile.Result, error) {
	return OutcomeOf(reconcile.Result{}, err)
}

// OutcomeOf is Outcome for a reconcile that asks, in result, to be
// looked at again when it ends without an error.
func OutcomeOf(result reconcile.Result, err error) (reconcile.Result, error) {
	if err == nil {
		return result, nil
	}
	if errors.Is(err, ErrConflict) || apierrors.IsConflict(err) {
		return reconcile.Result{RequeueAfter: ConflictWait}, nil
	}
	return reconcile.Result{}, err
}

// RequeueAfter returns the result of a reconcile that waits for itself.
func RequeueAfter(d time.Duration) reconcile.Result {
	return reconcile.Result{RequeueAfter: d}
}
