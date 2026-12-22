package controller

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"managed-database-operator/api/v1alpha1"
)

var (
	marked = metav1.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	now    = metav1.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
)

func resource(status v1alpha1.ManagedDatabaseStatus) *v1alpha1.ManagedDatabase {
	return &v1alpha1.ManagedDatabase{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "orders", UID: "1234-abcd"},
		Status:     status,
	}
}

func TestChooseAction(t *testing.T) {
	tests := []struct {
		deleting bool
		id       string
		marker   *metav1.Time
		want     action
	}{
		{false, "", nil, actionCreate},
		{false, "", &marked, actionNeedsHuman},
		{false, "db-1", nil, actionObserve},
		{false, "db-1", &marked, actionObserve},
		{true, "", nil, actionRelease},
		{true, "", &marked, actionNeedsHuman},
		{true, "db-1", nil, actionDelete},
		{true, "db-1", &marked, actionDelete},
	}
	for _, tt := range tests {
		db := resource(v1alpha1.ManagedDatabaseStatus{DatabaseID: tt.id, CreateAttemptedAt: tt.marker})
		if tt.deleting {
			db.DeletionTimestamp = &now
		}
		if got := chooseAction(db); got != tt.want {
			t.Errorf("deleting=%v id=%q marked=%v: action %d, want %d", tt.deleting, tt.id, tt.marker != nil, got, tt.want)
		}
	}
}

func TestRecheckAfter(t *testing.T) {
	want := map[v1alpha1.State]time.Duration{
		v1alpha1.StateProvisioning: 5 * time.Second,
		v1alpha1.StateReady:        time.Minute,
		v1alpha1.StateFailed:       time.Minute,
		v1alpha1.StateUnknown:      time.Minute,
		v1alpha1.StateDeleting:     time.Minute,
	}
	for state, delay := range want {
		if got := recheckAfter(state); got != delay {
			t.Errorf("%s: %v, want %v", state, got, delay)
		}
	}
}
