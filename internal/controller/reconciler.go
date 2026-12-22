package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"managed-database-operator/api/v1alpha1"
	"managed-database-operator/internal/provisioner"
)

const (
	finalizer = "demo.example.com/database"
	// A POST takes up to 10 s and the rest saves its result, within the 30 s shutdown grace.
	createBudget = 25 * time.Second
)

// API is what the reconciler needs from the provisioning API.
type API interface {
	Create(ctx context.Context, name, engine string, sizeGB int) (string, error)
	Get(ctx context.Context, id string) (provisioner.Database, error)
	Delete(ctx context.Context, id string) error
}

type Reconciler struct {
	Client client.Client
	API    API
}

func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	db := &v1alpha1.ManagedDatabase{}
	if err := r.Client.Get(ctx, req.NamespacedName, db); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if db.DeletionTimestamp.IsZero() && controllerutil.AddFinalizer(db, finalizer) {
		if err := r.Client.Update(ctx, db); err != nil {
			return reconcile.Result{}, err
		}
	}
	switch chooseAction(db) {
	case actionCreate:
		return r.create(ctx, db)
	case actionObserve:
		return r.observe(ctx, db)
	case actionDelete:
		return reconcile.Result{}, r.delete(ctx, db)
	case actionRelease:
		return reconcile.Result{}, r.release(ctx, db)
	}
	return r.report(ctx, db, needsHuman(db))
}

// create is the only sender of a POST, and only right after the API server accepted the marker.
func (r *Reconciler) create(ctx context.Context, db *v1alpha1.ManagedDatabase) (reconcile.Result, error) {
	db.Status = attemptStarted(db.Status, metav1.Now())
	// A stale resource gets a Conflict here.
	if err := r.Client.Status().Update(ctx, db); err != nil {
		return reconcile.Result{}, err
	}
	// A shutdown must not lose the outcome of a POST.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), createBudget)
	defer cancel()

	id, err := r.API.Create(ctx, externalName(db), db.Spec.Engine, db.Spec.SizeGB)
	switch {
	case err == nil:
		log.FromContext(ctx).Info("database created", "databaseID", id)
		if err := r.saveID(ctx, db, id); err != nil {
			return reconcile.Result{}, err
		}
		return reconcile.Result{RequeueAfter: recheckAfter(db.Status.State)}, nil
	case errors.Is(err, provisioner.ErrNotProcessed):
		// One attempt: a blind retry could erase a newer marker.
		db.Status = notProcessed(db.Status, err)
		return reconcile.Result{}, errors.Join(err, r.Client.Status().Update(ctx, db))
	}
	log.FromContext(ctx).Error(err, "create outcome is unknown", "externalName", externalName(db))
	return r.report(ctx, db, needsHuman(db))
}

// saveID retries until the deadline, because a lost ID orphans the database.
func (r *Reconciler) saveID(ctx context.Context, db *v1alpha1.ManagedDatabase, id string) error {
	// No optimistic lock: a parallel edit must not block the ID.
	patch := client.MergeFrom(db.DeepCopy())
	db.Status = created(db.Status, id)
	for delay := 100 * time.Millisecond; ; delay = min(2*delay, 2*time.Second) {
		err := r.Client.Status().Patch(ctx, db, patch)
		if err == nil || apierrors.IsNotFound(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("database %s was created but its ID is not saved: %w", id, err)
		case <-time.After(delay):
		}
	}
}

func (r *Reconciler) observe(ctx context.Context, db *v1alpha1.ManagedDatabase) (reconcile.Result, error) {
	found, err := r.API.Get(ctx, db.Status.DatabaseID)
	switch {
	case errors.Is(err, provisioner.ErrNotFound):
		return r.report(ctx, db, gone(db.Status))
	case err != nil:
		// The last known state stays until the API answers.
		return reconcile.Result{}, err
	}
	return r.report(ctx, db, observed(db.Status, found))
}

func (r *Reconciler) delete(ctx context.Context, db *v1alpha1.ManagedDatabase) error {
	if err := r.API.Delete(ctx, db.Status.DatabaseID); err != nil {
		// The finalizer stays for as long as the database may exist.
		_, saveErr := r.report(ctx, db, deleteFailed(db.Status, err))
		return errors.Join(err, saveErr)
	}
	return r.release(ctx, db)
}

func (r *Reconciler) release(ctx context.Context, db *v1alpha1.ManagedDatabase) error {
	if !controllerutil.RemoveFinalizer(db, finalizer) {
		return nil
	}
	return r.Client.Update(ctx, db)
}

// report saves a changed status and schedules the next look at the resource.
func (r *Reconciler) report(ctx context.Context, db *v1alpha1.ManagedDatabase, status v1alpha1.ManagedDatabaseStatus) (reconcile.Result, error) {
	if status != db.Status {
		db.Status = status
		if err := r.Client.Status().Update(ctx, db); err != nil {
			return reconcile.Result{}, err
		}
	}
	return reconcile.Result{RequeueAfter: recheckAfter(status.State)}, nil
}
