package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"managed-database-operator/api/v1alpha1"
	"managed-database-operator/internal/provisioner"
)

var (
	errBoom     = errors.New("boom")
	groupKind   = schema.GroupResource{Group: "demo.example.com", Resource: "manageddatabases"}
	errConflict = apierrors.NewConflict(groupKind, key.Name, errBoom)
	errGone     = apierrors.NewNotFound(groupKind, key.Name)
)

func isNotProcessed(err error) bool { return errors.Is(err, provisioner.ErrNotProcessed) }

func (w *world) expect(state v1alpha1.State, id string) v1alpha1.ManagedDatabaseStatus {
	w.t.Helper()
	got := w.resource().Status
	if got.State != state || got.DatabaseID != id {
		w.t.Fatalf("status %+v, want state %s and ID %q", got, state, id)
	}
	return got
}

func TestCreateSavesTheID(t *testing.T) {
	w := newWorld(t)
	if result := w.mustReconcile(); result.RequeueAfter != 5*time.Second {
		t.Errorf("requeue after %v", result.RequeueAfter)
	}
	w.expect(v1alpha1.StateProvisioning, "db-1")
	if got := w.resource().Finalizers; len(got) != 1 || got[0] != finalizer {
		t.Errorf("finalizers %v", got)
	}
}

func TestNoPostWithoutAnAcceptedMarker(t *testing.T) {
	for name, tt := range map[string]struct {
		op  string
		err error
	}{
		"reading fails":   {"get", errBoom},
		"finalizer fails": {"update", errBoom},
		"marker fails":    {"status update", errBoom},
		"marker conflict": {"status update", errConflict},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.fail(tt.op, 1, tt.err)
			if _, err := w.reconcile(); !errors.Is(err, tt.err) {
				t.Errorf("error %v, want %v", err, tt.err)
			}
			if w.count("POST") != 0 {
				t.Error("POST sent")
			}
		})
	}
}

func TestStaleResourceSendsNoPost(t *testing.T) {
	w := newWorld(t)
	w.mustReconcile()
	stale := w.resource()
	stale.Status = v1alpha1.ManagedDatabaseStatus{}
	stale.ResourceVersion = "1"
	w.client = staleGet{w.client, stale}

	if _, err := w.reconcile(); !apierrors.IsConflict(err) {
		t.Errorf("error %v, want a conflict", err)
	}
	if w.count("POST") != 1 {
		t.Errorf("calls %v", w.calls)
	}
}

func TestMissingResourceIsIgnored(t *testing.T) {
	w := newWorld(t)
	w.fail("get", 1, errGone)
	if result := w.mustReconcile(); result.RequeueAfter != 0 || len(w.calls) != 1 {
		t.Errorf("result %+v, calls %v", result, w.calls)
	}
}

func TestNotProcessedIsRetried(t *testing.T) {
	w := newWorld(t)
	w.api.replies = []error{fmt.Errorf("%w: answered 503", provisioner.ErrNotProcessed)}
	if _, err := w.reconcile(); !isNotProcessed(err) {
		t.Fatalf("error %v", err)
	}
	got := w.expect(v1alpha1.StateProvisioning, "")
	if got.CreateAttemptedAt != nil || !strings.Contains(got.Message, "answered 503") {
		t.Errorf("status %+v", got)
	}

	w.mustReconcile()
	w.expect(v1alpha1.StateProvisioning, "db-1")
}

func TestFailedMarkerRemovalIsNotRetried(t *testing.T) {
	w := newWorld(t)
	w.api.replies = []error{provisioner.ErrNotProcessed}
	writes := 0
	w.intercept = func(op string, apply func() error) error {
		if op == "status update" {
			if writes++; writes == 2 {
				return errBoom
			}
		}
		return apply()
	}
	if _, err := w.reconcile(); !errors.Is(err, errBoom) || !isNotProcessed(err) {
		t.Errorf("error %v", err)
	}
	if writes != 2 {
		t.Errorf("%d status writes", writes)
	}
}

func TestUnknownOutcomeNeverPostsAgain(t *testing.T) {
	w := newWorld(t)
	w.api.replies = []error{errBoom}
	for range 3 {
		if result := w.mustReconcile(); result.RequeueAfter != time.Minute {
			t.Errorf("requeue after %v", result.RequeueAfter)
		}
	}
	got := w.expect(v1alpha1.StateUnknown, "")
	if !strings.Contains(got.Message, "shop-orders-1234-abcd") || w.count("POST") != 1 {
		t.Errorf("status %+v, calls %v", got, w.calls)
	}
}

func TestSavingTheIDIsRetried(t *testing.T) {
	for _, failure := range []error{errBoom, errConflict} {
		synctest.Test(t, func(t *testing.T) {
			w := newWorld(t)
			w.fail("status patch", 3, failure)
			w.mustReconcile()
			w.expect(v1alpha1.StateProvisioning, "db-1")
		})
	}
}

func TestSavingTheIDSurvivesAParallelEdit(t *testing.T) {
	w := newWorld(t)
	w.intercept = func(op string, apply func() error) error {
		if op == "POST" {
			edited := w.resource()
			edited.Labels = map[string]string{"team": "shop"}
			if err := w.store.Update(context.Background(), edited); err != nil {
				t.Fatal(err)
			}
		}
		return apply()
	}
	w.mustReconcile()
	w.expect(v1alpha1.StateProvisioning, "db-1")
	if w.count("status patch") != 1 {
		t.Errorf("calls %v", w.calls)
	}
}

func TestSavingTheIDStopsAtTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.fail("status patch", 1000, errBoom)
		start := time.Now()
		result, err := w.reconcile()
		if !errors.Is(err, errBoom) || !strings.Contains(err.Error(), "db-1") || result.RequeueAfter != 0 {
			t.Errorf("result %+v, error %v", result, err)
		}
		// 0.1 + 0.2 + 0.4 + 0.8 + 1.6 s, then every 2 s: 16 attempts fit in 25 s.
		if got := w.count("status patch"); time.Since(start) != 25*time.Second || got != 16 {
			t.Errorf("%d attempts in %v", got, time.Since(start))
		}
		w.mustReconcile()
		w.expect(v1alpha1.StateUnknown, "")
	})
}

func TestSavingTheIDOfAGoneResourceIsNotRetried(t *testing.T) {
	w := newWorld(t)
	w.fail("status patch", 2, errGone)
	if _, err := w.reconcile(); !apierrors.IsNotFound(err) || w.count("status patch") != 1 {
		t.Errorf("error %v, calls %v", err, w.calls)
	}
}

func TestShutdownDuringPostKeepsTheID(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	w.intercept = func(op string, apply func() error) error {
		if op == "POST" {
			cancel()
		}
		return apply()
	}
	if _, err := w.reconcileWith(ctx); err != nil {
		t.Fatal(err)
	}
	w.expect(v1alpha1.StateProvisioning, "db-1")
}

// ready returns a world whose database has reached Ready.
func ready(t *testing.T) *world {
	w := newWorld(t)
	w.mustReconcile()
	w.mustReconcile()
	w.mustReconcile()
	w.expect(v1alpha1.StateReady, "db-1")
	return w
}

func TestObserve(t *testing.T) {
	w := newWorld(t)
	w.mustReconcile()
	if result := w.mustReconcile(); result.RequeueAfter != 5*time.Second {
		t.Errorf("requeue after %v", result.RequeueAfter)
	}
	w.expect(v1alpha1.StateProvisioning, "db-1")
	if result := w.mustReconcile(); result.RequeueAfter != time.Minute {
		t.Errorf("requeue after %v", result.RequeueAfter)
	}
	if got := w.expect(v1alpha1.StateReady, "db-1"); got.Endpoint != "db-1:5432" {
		t.Errorf("endpoint %q", got.Endpoint)
	}
}

func TestStableResourceIsNotWritten(t *testing.T) {
	w := ready(t)
	w.calls = nil
	w.mustReconcile()
	if w.count("update", "status update", "status patch", "POST") != 0 {
		t.Errorf("calls %v", w.calls)
	}
}

func TestFailedReadKeepsTheStatus(t *testing.T) {
	w := ready(t)
	before := w.resource().ResourceVersion
	w.fail("GET", 1, errBoom)
	if result, err := w.reconcile(); !errors.Is(err, errBoom) || result.RequeueAfter != 0 {
		t.Errorf("result %+v, error %v", result, err)
	}
	if got := w.resource().ResourceVersion; got != before {
		t.Errorf("resource written: version %s, was %s", got, before)
	}
}

func TestLostDatabaseIsNotRecreated(t *testing.T) {
	w := ready(t)
	delete(w.api.live, "db-1")
	w.mustReconcile()
	w.mustReconcile()
	w.expect(v1alpha1.StateFailed, "db-1")
	if w.count("POST") != 1 {
		t.Errorf("calls %v", w.calls)
	}
}

func TestFailedStatusWriteIsReturned(t *testing.T) {
	w := newWorld(t)
	w.mustReconcile()
	w.mustReconcile()
	w.fail("status update", 1, errConflict)
	if result, err := w.reconcile(); !apierrors.IsConflict(err) || result.RequeueAfter != 0 {
		t.Errorf("result %+v, error %v", result, err)
	}
}
