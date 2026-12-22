package controller

import (
	"context"
	"fmt"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"managed-database-operator/api/v1alpha1"
	"managed-database-operator/internal/provisioner"
)

var key = types.NamespacedName{Namespace: "shop", Name: "orders"}

// world is a fake cluster and a fake provisioning API; every call of the reconciler passes through call.
type world struct {
	t         *testing.T
	store     client.WithWatch // the cluster as a test sees it, not intercepted
	client    client.Client    // the cluster as the reconciler sees it
	api       *fakeAPI
	calls     []string
	intercept func(op string, apply func() error) error
}

func newWorld(t *testing.T) *world {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, store: fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.ManagedDatabase{}).Build()}
	w.api = &fakeAPI{world: w, live: map[string]provisioner.Database{}}
	w.client = interceptor.NewClient(w.store, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			return w.call(ctx, "get", func() error { return c.Get(ctx, key, obj, opts...) })
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			return w.call(ctx, "update", func() error { return c.Update(ctx, obj, opts...) })
		},
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			return w.call(ctx, "status update", func() error { return c.SubResource(sub).Update(ctx, obj, opts...) })
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			return w.call(ctx, "status patch", func() error { return c.SubResource(sub).Patch(ctx, obj, patch, opts...) })
		},
	})
	db := &v1alpha1.ManagedDatabase{
		ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, UID: "1234-abcd"},
		Spec:       v1alpha1.ManagedDatabaseSpec{Engine: "postgres", SizeGB: 20},
	}
	if err := w.store.Create(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *world) call(ctx context.Context, op string, apply func() error) error {
	w.calls = append(w.calls, op)
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.intercept != nil {
		return w.intercept(op, apply)
	}
	return apply()
}

// fail makes the next calls of one kind return err without being applied.
func (w *world) fail(op string, times int, err error) {
	w.intercept = func(got string, apply func() error) error {
		if got == op && times > 0 {
			times--
			return err
		}
		return apply()
	}
}

func (w *world) count(ops ...string) (n int) {
	for _, call := range w.calls {
		if slices.Contains(ops, call) {
			n++
		}
	}
	return n
}

func (w *world) reconcileWith(ctx context.Context) (reconcile.Result, error) {
	return (&Reconciler{Client: w.client, API: w.api}).Reconcile(ctx, reconcile.Request{NamespacedName: key})
}

func (w *world) reconcile() (reconcile.Result, error) {
	return w.reconcileWith(context.Background())
}

func (w *world) mustReconcile() reconcile.Result {
	w.t.Helper()
	result, err := w.reconcile()
	if err != nil {
		w.t.Fatal(err)
	}
	return result
}

// resource returns nil once the resource is gone.
func (w *world) resource() *v1alpha1.ManagedDatabase {
	w.t.Helper()
	db := &v1alpha1.ManagedDatabase{}
	err := w.store.Get(context.Background(), key, db)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return db
}

type fakeAPI struct {
	world   *world
	live    map[string]provisioner.Database
	created []string // external names, one per database ever created
	replies []error  // errors for the next creates; only ErrNotProcessed creates nothing
}

func (a *fakeAPI) Create(ctx context.Context, name, engine string, sizeGB int) (string, error) {
	id := fmt.Sprintf("db-%d", len(a.created)+1)
	err := a.world.call(ctx, "POST", func() error {
		if db := a.world.resource(); db == nil || db.Status.CreateAttemptedAt == nil {
			a.world.t.Error("POST sent without a recorded attempt")
		}
		if name != "shop-orders-1234-abcd" || engine != "postgres" || sizeGB != 20 {
			a.world.t.Errorf("POST of %q %q %d", name, engine, sizeGB)
		}
		var reply error
		if len(a.replies) > 0 {
			reply, a.replies = a.replies[0], a.replies[1:]
		}
		if !isNotProcessed(reply) {
			a.created = append(a.created, name)
			a.live[id] = provisioner.Database{State: provisioner.StateProvisioning}
		}
		return reply
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// Get reports PROVISIONING once and READY from then on.
func (a *fakeAPI) Get(ctx context.Context, id string) (found provisioner.Database, err error) {
	err = a.world.call(ctx, "GET", func() error {
		var ok bool
		if found, ok = a.live[id]; !ok {
			return provisioner.ErrNotFound
		}
		a.live[id] = provisioner.Database{State: provisioner.StateReady, Endpoint: id + ":5432"}
		return nil
	})
	return found, err
}

func (a *fakeAPI) Delete(ctx context.Context, id string) error {
	return a.world.call(ctx, "DELETE", func() error {
		delete(a.live, id)
		return nil
	})
}

// staleGet serves an outdated resource, as a lagging cache would.
type staleGet struct {
	client.Client
	stale *v1alpha1.ManagedDatabase
}

func (s staleGet) Get(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	s.stale.DeepCopyInto(obj.(*v1alpha1.ManagedDatabase))
	return nil
}
