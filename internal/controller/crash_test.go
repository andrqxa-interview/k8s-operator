package controller

import (
	"errors"
	"fmt"
	"testing"
	"testing/synctest"

	"managed-database-operator/api/v1alpha1"
	"managed-database-operator/internal/provisioner"
)

type crash struct{}

// interrupt breaks the call number at, before or after it takes effect.
type interrupt struct {
	at           int
	after, crash bool
}

func (i interrupt) install(w *world) {
	n := 0
	w.intercept = func(_ string, apply func() error) error {
		if n++; n != i.at {
			return apply()
		}
		if i.after {
			_ = apply()
		}
		if i.crash {
			panic(crash{})
		}
		return errBoom
	}
}

// run reconciles once; a crash ends the process, and the next call is a new one.
func (w *world) run() (err error) {
	defer func() {
		if p := recover(); p != nil {
			if _, ok := p.(crash); !ok {
				panic(p)
			}
			err = errBoom
		}
	}()
	_, err = w.reconcile()
	return err
}

// settle reconciles until a clean run leaves the resource gone, Ready or Unknown.
func (w *world) settle() {
	w.t.Helper()
	for range 10 {
		if w.run() != nil {
			continue
		}
		db := w.resource()
		if db == nil || db.Status.State == v1alpha1.StateUnknown ||
			db.Status.State == v1alpha1.StateReady && db.DeletionTimestamp.IsZero() {
			return
		}
	}
	w.t.Fatalf("no stable state, calls %v", w.calls)
}

// lifecycle creates, observes and deletes a database, and returns the number of calls made.
func lifecycle(t *testing.T, replies []error, i interrupt) int {
	w := newWorld(t)
	w.api.replies = replies
	i.install(w)

	w.settle()
	w.settle() // another look at a settled resource must not add a database
	status := w.resource().Status
	switch status.State {
	case v1alpha1.StateReady:
		if found := w.api.live[status.DatabaseID]; found.Endpoint == "" || found.Endpoint != status.Endpoint {
			t.Errorf("status %+v, database %+v", status, found)
		}
	case v1alpha1.StateUnknown:
		if status.DatabaseID != "" {
			t.Errorf("Unknown with ID %q", status.DatabaseID)
		}
	}

	w.delete()
	w.settle()
	switch db := w.resource(); {
	case status.DatabaseID != "":
		if db != nil || len(w.api.live) != 0 {
			t.Errorf("after deletion: resource %+v, databases %v", db, w.api.live)
		}
	case db == nil || len(db.Finalizers) != 1:
		t.Errorf("unknown outcome released: resource %+v", db)
	}

	if len(w.api.created) > 1 {
		t.Errorf("%d databases created, calls %v", len(w.api.created), w.calls)
	}
	return len(w.calls)
}

func TestInterruptedAtEveryCall(t *testing.T) {
	notProcessed := fmt.Errorf("%w: answered 503", provisioner.ErrNotProcessed)
	for name, replies := range map[string][]error{
		"201":          nil,
		"500":          {errors.New("answered 500")},
		"503 then 201": {notProcessed},
	} {
		t.Run(name, func(t *testing.T) {
			var total int
			synctest.Test(t, func(t *testing.T) { total = lifecycle(t, replies, interrupt{}) })
			if total == 0 {
				t.Fatal("no calls")
			}
			for at := 1; at <= total; at++ {
				for _, after := range []bool{false, true} {
					for _, crashed := range []bool{false, true} {
						i := interrupt{at: at, after: after, crash: crashed}
						t.Run(fmt.Sprintf("%+v", i), func(t *testing.T) {
							synctest.Test(t, func(t *testing.T) { lifecycle(t, replies, i) })
						})
					}
				}
			}
			t.Logf("%d calls, %d interrupted runs", total, 4*total)
		})
	}
}
